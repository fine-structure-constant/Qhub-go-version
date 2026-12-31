package qoder

import (
	"context"
	"encoding/json"
	"math"
	"net/http"
	"strconv"
	"time"
)

// A team pool may be shared by several accounts. Do not include it in the
// personal total or use the account-wide usage to bill individual keys.
type quotaPart struct {
	Total     *float64 `json:"total,omitempty"`
	Used      *float64 `json:"used,omitempty"`
	Remaining *float64 `json:"remaining,omitempty"`
	Unlimited bool     `json:"unlimited,omitempty"`
}

type quotaSnapshot struct {
	quotaPart
	Shared  *quotaPart `json:"shared,omitempty"`
	Updated *time.Time `json:"updated_at,omitempty"`
}

func quantity(m object, keys ...string) *float64 {
	for _, k := range keys {
		v, ok := m[k].(float64)
		if s, isString := m[k].(string); isString {
			var err error
			v, err = strconv.ParseFloat(s, 64)
			ok = err == nil
		}
		if ok && v >= -1 && v <= 1e12 {
			return &v
		}
	}
	return nil
}

func readPart(m object, shared bool) *quotaPart {
	if v, ok := m["available"]; ok && v != true && v != "true" && v != float64(1) && v != "1" {
		return nil
	}
	q := quotaPart{Total: quantity(m, "total", "size", "cap"), Used: quantity(m, "used"), Remaining: quantity(m, "remaining", "remain", "balance")}
	if shared && m["cap"] != nil {
		q.Total = quantity(m, "cap", "total", "size")
	}
	if q.Used != nil && *q.Used < 0 {
		q.Used = nil
	}
	if q.Remaining != nil && *q.Remaining < 0 {
		q.Remaining = nil
	}
	if q.Total != nil && *q.Total < 0 {
		if !shared {
			return nil
		}
		q.Total, q.Remaining, q.Unlimited = nil, nil, true
		return &q
	}
	switch {
	case q.Total == nil && q.Remaining != nil && q.Used != nil:
		n := *q.Remaining + *q.Used
		q.Total = &n
	case q.Total != nil && q.Remaining == nil && q.Used != nil:
		n := math.Max(0, *q.Total-*q.Used)
		q.Remaining = &n
	case q.Total != nil && q.Remaining != nil && q.Used == nil && *q.Total >= *q.Remaining:
		n := *q.Total - *q.Remaining
		q.Used = &n
	}
	if q.Total == nil && q.Remaining == nil && q.Used == nil {
		return nil
	}
	return &q
}

func sumParts(a, b *float64) *float64 {
	if a == nil || b == nil {
		return nil
	}
	sum := *a + *b
	return &sum
}

func parseQuota(payload object) *quotaSnapshot {
	if data, ok := payload["data"].(object); ok {
		payload = data
	}
	var result quotaSnapshot
	found := false
	for _, group := range [][]string{
		{"userQuota", "planQuota", "subscriptionQuota", "baseQuota"},
		{"addOnQuota", "resourcePackages", "resourcePackage", "bonus"},
		{"dedicatedResourcePackages", "dedicatedResourcePackage", "exclusivePackages", "sotaPackages", "sotaQuota", "sotaCredits"},
		{"orgResourcePackage", "sharedQuota", "teamQuota", "poolQuota", "sharedCredits", "sharedCredit"},
	} {
		shared := group[0] == "orgResourcePackage"
		for _, key := range group {
			items := objects(payload[key])
			if part, ok := payload[key].(object); ok {
				items = []object{part}
			}
			if len(items) == 0 {
				continue
			}
			for _, item := range items {
				q := readPart(item, shared)
				if q == nil {
					continue
				}
				if shared {
					result.Shared = q
					break
				}
				if !found {
					result.quotaPart = *q
					found = true
					continue
				}
				result.Total = sumParts(result.Total, q.Total)
				result.Used = sumParts(result.Used, q.Used)
				result.Remaining = sumParts(result.Remaining, q.Remaining)
			}
			break // aliases may describe the same pool
		}
	}
	if !found && result.Shared == nil {
		return nil
	}
	return &result
}

func savedQuota(raw json.RawMessage) *quotaSnapshot {
	var m object
	if json.Unmarshal(raw, &m) != nil {
		return nil
	}
	q := &quotaSnapshot{}
	part := readPart(m, false)
	if part != nil {
		q.quotaPart = *part
	}
	if shared, ok := m["shared"].(object); ok {
		q.Shared = readPart(shared, true)
	}
	if part == nil && q.Shared == nil {
		return nil
	}
	stamp, _ := json.Marshal(m["updated_at"])
	if at := expiry(stamp); !at.IsZero() {
		q.Updated = &at
	}
	return q
}

// Keep the latest successful read in memory. A failed refresh must never
// turn a cached quota into zero, nor rewrite the user's credential file.
func (p *Provider) RefreshQuota(ctx context.Context, id string) error {
	a, err := p.refreshed(ctx, id, false)
	if err != nil {
		return err
	}
	ep, err := p.endpoints(a.Realm, a.VPC)
	if err != nil {
		return err
	}
	var payload object
	if err := p.accountJSON(ctx, http.MethodGet, ep.accounts+"/api/v2/quota/usage", a.AccessToken, nil, &payload); err != nil {
		return &APIError{502, "无法从 Qoder 获取额度，请检查账号授权和区域"}
	}
	q := parseQuota(payload)
	if q == nil {
		return &APIError{502, "Qoder 未返回可识别的额度，已保留原数据"}
	}
	now := time.Now().UTC()
	q.Updated = &now
	p.store.mu.Lock()
	defer p.store.mu.Unlock()
	current, ok := p.store.accounts[id]
	if !ok || current.Realm != a.Realm || current.VPC != a.VPC || current.AccessToken != a.AccessToken {
		return &APIError{409, "账号已更新，请重新同步额度"}
	}
	current.quota = q
	p.store.accounts[id] = current
	return nil
}
