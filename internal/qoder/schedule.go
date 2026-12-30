package qoder

import (
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"path"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"time"
)

type schedule struct {
	Rules   []accountRule `json:"rules"`
	Tiers   []accountTier `json:"tiers"`
	Policy  accountPolicy `json:"policy"`
	Enabled bool          `json:"board_enabled"`
	file    string
}

type accountRule struct {
	Enabled  *bool    `json:"enabled"`
	Priority int      `json:"priority"`
	Model    string   `json:"model"`
	Realm    string   `json:"realm"`
	KeyIDs   []string `json:"key_ids"`
	Accounts []string `json:"accounts"`
	Groups   []string `json:"groups"`
	Strategy string   `json:"strategy"`
}

type accountTier struct {
	ID       string             `json:"id"`
	Name     string             `json:"name"`
	Accounts []string           `json:"accounts"`
	Weights  map[string]float64 `json:"weights"`
}

type accountPolicy struct {
	Strategy     string  `json:"strategy"`
	Affinity     *bool   `json:"session_affinity"`
	Unknown      float64 `json:"unknown_credit_weight"`
	AttemptLimit int     `json:"max_retry_accounts"`
}

type binding struct {
	uid     string
	expires time.Time
}

func (p *Provider) ReloadSchedule() error {
	filename := filepath.Join(p.settings.AccountsDir, "admin", "routing.json")
	value := schedule{file: filename, Policy: accountPolicy{Unknown: 1}}
	data, err := os.ReadFile(filename)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("read Qoder account schedule: %w", err)
	}
	if err == nil {
		if err := json.Unmarshal(data, &value); err != nil {
			return fmt.Errorf("invalid Qoder account schedule: %w", err)
		}
	}
	if !strategySupported(value.Policy.Strategy) || value.Policy.Unknown < 0 || value.Policy.AttemptLimit < 0 {
		return errors.New("invalid Qoder account routing policy")
	}
	for _, rule := range value.Rules {
		if _, err := path.Match(rule.Model, ""); err != nil || !strategySupported(rule.Strategy) || (rule.Realm != "" && rule.Realm != "cn" && rule.Realm != "intl") {
			return errors.New("invalid rule in Qoder account schedule")
		}
	}
	for _, tier := range value.Tiers {
		for _, weight := range tier.Weights {
			if weight < 0 || weight > 1000000 {
				return errors.New("invalid weight in Qoder account schedule")
			}
		}
	}
	sort.SliceStable(value.Rules, func(i, j int) bool { return value.Rules[i].Priority < value.Rules[j].Priority })
	p.mu.Lock()
	defer p.mu.Unlock()
	p.plan = value
	p.cursors = make(map[string]uint64)
	p.weights = make(map[string]map[string]float64)
	return nil
}

func strategySupported(value string) bool {
	switch value {
	case "", "round-robin", "weighted-round-robin", "credit-weighted-round-robin", "fill-first":
		return true
	}
	return false
}

func (p *Provider) scheduleInfo() map[string]any {
	p.mu.Lock()
	defer p.mu.Unlock()
	return map[string]any{"file": p.plan.file, "policy": p.plan.Policy, "tiers": p.plan.Tiers, "rules": len(p.plan.Rules)}
}

func (p *Provider) attemptLimit() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.plan.Policy.AttemptLimit > 0 {
		return min(32, p.plan.Policy.AttemptLimit)
	}
	return 32
}

func (p *Provider) markCooldown(id string, duration time.Duration) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.cooldown[id] = time.Now().Add(duration)
}

func (p *Provider) choose(in Input, publicModel, session string, tried map[string]bool) (account, bool) {
	items := p.store.snapshot()
	cn := p.knownModel("cn", publicModel)
	intl := p.knownModel("intl", publicModel)
	p.mu.Lock()
	defer p.mu.Unlock()
	realm, strategy := in.Realm, p.plan.Policy.Strategy
	var allowed accountRule
	for _, rule := range p.plan.Rules {
		if rule.Enabled != nil && !*rule.Enabled || len(rule.KeyIDs) > 0 && !slices.Contains(rule.KeyIDs, in.Tenant) {
			continue
		}
		matched, _ := path.Match(strings.ToLower(rule.Model), strings.ToLower(publicModel))
		if !matched && rule.Model != "" && rule.Model != "*" || realm != "" && rule.Realm != "" && realm != rule.Realm {
			continue
		}
		allowed = rule
		if realm == "" {
			realm = rule.Realm
		}
		if strategy == "" {
			strategy = rule.Strategy
		}
		break
	}
	locked := realm != "" || cn != intl
	if realm == "" {
		realm = p.settings.DefaultRealm
		switch {
		case cn && !intl:
			realm = "cn"
		case intl && !cn:
			realm = "intl"
		}
	}
	now := time.Now()
	eligible := func(a account) bool {
		return a.Enabled && !tried[a.UID] && !now.Before(p.cooldown[a.UID]) &&
			(usableToken(a, now) || a.RefreshToken != "" || a.PAT != "") &&
			(len(allowed.Accounts)+len(allowed.Groups) == 0 ||
				slices.Contains(allowed.Accounts, a.UID) || slices.Contains(allowed.Groups, a.Group))
	}
	for _, target := range []string{realm, otherRealm(realm)} {
		if locked && target != realm {
			break
		}
		rows := make(map[string]account)
		order := make([]string, 0, len(items))
		for _, a := range items {
			if a.Realm == target && eligible(a) {
				rows[a.UID] = a
				order = append(order, a.UID)
			}
		}
		tiers := p.plan.Tiers
		if len(tiers) == 0 && !p.plan.Enabled {
			tiers = []accountTier{{ID: "default", Accounts: order}}
		}
		scope := in.Tenant + "\x00" + target + "\x00" + publicModel
		key := scope + "\x00" + session
		affinity := session != "" && (p.plan.Policy.Affinity == nil || *p.plan.Policy.Affinity)
		for _, tier := range tiers {
			members, weights := tierMembers(tier, rows, strategy, p.plan.Policy.Unknown)
			if len(members) == 0 {
				continue
			}
			if affinity {
				b := p.affinity[key]
				if now.Before(b.expires) && slices.Contains(members, b.uid) {
					return rows[b.uid], true
				}
			}
			chosen := p.chooseTier(scope+"\x00"+tier.ID, strategy, members, weights)
			if affinity {
				if len(p.affinity) >= 2048 {
					for k, item := range p.affinity {
						if now.After(item.expires) || len(p.affinity) >= 2048 {
							delete(p.affinity, k)
						}
					}
				}
				p.affinity[key] = binding{chosen, now.Add(time.Hour)}
			}
			return rows[chosen], true
		}
	}
	return account{}, false
}

func tierMembers(tier accountTier, rows map[string]account, strategy string, unknown float64) ([]string, map[string]float64) {
	var members []string
	weights := make(map[string]float64)
	for _, id := range tier.Accounts {
		row, ok := rows[id]
		if !ok {
			continue
		}
		weight := 1.0
		if strategy == "weighted-round-robin" || strategy == "credit-weighted-round-robin" {
			if fixed, ok := tier.Weights[id]; ok {
				weight = fixed
			}
			if strategy == "credit-weighted-round-robin" {
				var credits struct {
					Remaining *float64 `json:"remain"`
					Effective *float64 `json:"remain_effective"`
				}
				balance := unknown
				if json.Unmarshal(row.raw["credits"], &credits) == nil {
					if credits.Effective != nil {
						balance = *credits.Effective
					} else if credits.Remaining != nil {
						balance = *credits.Remaining
					}
				}
				weight *= min(1e9, math.Max(0, balance))
			}
		}
		if weight > 0 {
			members = append(members, id)
			weights[id] = weight
		}
	}
	return members, weights
}

func (p *Provider) chooseTier(scope, strategy string, members []string, weights map[string]float64) string {
	switch strategy {
	case "fill-first":
		return members[0]
	case "weighted-round-robin", "credit-weighted-round-robin":
		key := scope + "\x00" + strings.Join(members, "\x00")
		counters := p.weights[key]
		if counters == nil {
			if len(p.weights) >= 512 {
				clear(p.weights)
			}
			counters = make(map[string]float64)
			p.weights[key] = counters
		}
		chosen, total := members[0], 0.0
		for _, id := range members {
			counters[id] += weights[id]
			total += weights[id]
			if counters[id] > counters[chosen] {
				chosen = id
			}
		}
		counters[chosen] -= total
		return chosen
	default:
		if len(p.cursors) >= 512 {
			clear(p.cursors)
		}
		index := p.cursors[scope] % uint64(len(members))
		p.cursors[scope]++
		return members[index]
	}
}

func otherRealm(realm string) string {
	if realm == "cn" {
		return "intl"
	}
	return "cn"
}
