package qoder

import (
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"qoderhub/internal/privatefile"
)

type account struct {
	UID          string    `json:"uid"`
	Nickname     string    `json:"nickname"`
	Group        string    `json:"group"`
	Realm        string    `json:"realm"`
	Domain       string    `json:"domain"`
	VPC          string    `json:"vpcEndpoint"`
	AccessToken  string    `json:"accessToken"`
	RefreshToken string    `json:"refreshToken"`
	PAT          string    `json:"personalToken"`
	Enabled      bool      `json:"enabled"`
	UserType     string    `json:"userType"`
	OrgID        string    `json:"organizationId"`
	OrgName      string    `json:"organizationName"`
	Source       string    `json:"source"`
	Expires      time.Time `json:"-"`
	path         string
	raw          map[string]json.RawMessage
	quota        *quotaSnapshot
}

type AccountView struct {
	ID        string         `json:"id"`
	Name      string         `json:"name"`
	Group     string         `json:"group,omitempty"`
	Realm     string         `json:"realm"`
	Source    string         `json:"source,omitempty"`
	Enabled   bool           `json:"enabled"`
	Ready     bool           `json:"ready"`
	Expires   *time.Time     `json:"expires_at,omitempty"`
	Issues    string         `json:"issue,omitempty"`
	Balance   *float64       `json:"balance,omitempty"`
	BalanceAt *time.Time     `json:"balance_at,omitempty"`
	Quota     *quotaSnapshot `json:"quota,omitempty"`
}

func (a account) creditBalance() (*float64, *time.Time) {
	if q := a.quota; q != nil {
		balance := q.Remaining
		if q.Shared != nil && q.Shared.Remaining != nil {
			if balance == nil {
				balance = q.Shared.Remaining
			} else {
				balance = sumParts(balance, q.Shared.Remaining)
			}
		}
		return balance, q.Updated
	}
	var credits struct {
		Remaining *float64        `json:"remain"`
		Effective *float64        `json:"remain_effective"`
		Updated   json.RawMessage `json:"updated_at"`
	}
	if json.Unmarshal(a.raw["credits"], &credits) != nil {
		return nil, nil
	}
	if credits.Effective != nil {
		credits.Remaining = credits.Effective
	}
	if at := expiry(credits.Updated); !at.IsZero() {
		return credits.Remaining, &at
	}
	return credits.Remaining, nil
}

type accountStore struct {
	dir      string
	deviceID string
	mu       sync.Mutex
	accounts map[string]account
	order    []string
	skipped  int
}

var safeID = regexp.MustCompile(`^[A-Za-z0-9_-]{1,100}$`)

func openAccounts(dir string) (*accountStore, error) {
	store := &accountStore{dir: dir, accounts: make(map[string]account)}
	files, err := os.ReadDir(dir)
	if errors.Is(err, os.ErrNotExist) {
		return store, nil
	}
	if err != nil {
		return nil, err
	}
	for _, file := range files {
		if !file.Type().IsRegular() || filepath.Ext(file.Name()) != ".json" ||
			file.Name() == "settings.json" || file.Name() == "active_realm.json" {
			continue
		}
		filename := filepath.Join(dir, file.Name())
		data, err := os.ReadFile(filename)
		if err != nil {
			store.skipped++
			continue
		}
		var identity struct {
			UID string `json:"uid"`
		}
		if err := json.Unmarshal(data, &identity); err != nil {
			store.skipped++
			continue
		}
		if identity.UID == "" {
			continue
		}
		item, err := parseAccount(filename, data)
		if err != nil || store.accounts[item.UID].UID != "" {
			store.skipped++
			continue
		}
		store.accounts[item.UID] = item
		store.order = append(store.order, item.UID)
	}
	return store, nil
}

func parseAccount(filename string, data []byte) (account, error) {
	item := account{Enabled: true, path: filename}
	if err := json.Unmarshal(data, &item); err != nil {
		return item, err
	}
	if item.UID == "" {
		return item, errors.New("missing account UID")
	}
	if err := json.Unmarshal(data, &item.raw); err != nil {
		return item, err
	}
	item.Expires = expiry(item.raw["expiresAt"])
	domain := strings.ToLower(item.Domain)
	if item.Realm != "cn" && item.Realm != "intl" {
		item.Realm = "cn"
		if domain == "qoder.com" || strings.HasSuffix(domain, ".qoder.com") || strings.HasSuffix(domain, ".qoder.sh") {
			item.Realm = "intl"
		}
	}
	if item.VPC == "" && strings.HasSuffix(domain, ".vpc.qoder.com.cn") &&
		(len(item.raw["vpcEndpoint"]) == 0 || string(item.raw["vpcEndpoint"]) == "null") {
		item.VPC = domain
	}
	if item.PAT == "" && strings.HasPrefix(item.AccessToken, "pt-") {
		item.PAT, item.AccessToken = item.AccessToken, ""
	}
	if item.UserType == "" {
		item.UserType = "personal_standard"
	}
	return item, nil
}

func expiry(raw json.RawMessage) time.Time {
	value := strings.Trim(string(raw), `"`)
	if parsed, err := time.Parse(time.RFC3339Nano, value); err == nil {
		return parsed
	}
	number, err := strconv.ParseFloat(value, 64)
	if err != nil || number <= 0 || number > 100000000000000 {
		return time.Time{}
	}
	if number >= 100000000000 {
		number /= 1000
	}
	return time.Unix(int64(number), 0).UTC()
}

func (s *accountStore) snapshot() []account {
	s.mu.Lock()
	defer s.mu.Unlock()
	result := make([]account, 0, len(s.order))
	for _, id := range s.order {
		result = append(result, s.accounts[id])
	}
	return result
}

func (s *accountStore) get(id string) (account, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	item, found := s.accounts[id]
	return item, found
}

func (s *accountStore) saveLocked(item account) error {
	if item.path == "" {
		if !safeID.MatchString(item.UID) || reservedID(item.UID) {
			return errors.New("account UID cannot be used as a filename")
		}
		item.path = filepath.Join(s.dir, item.UID+".json")
		if _, err := os.Lstat(item.path); !errors.Is(err, os.ErrNotExist) {
			return errors.New("target account filename already exists")
		}
	}
	data := make(map[string]json.RawMessage)
	for key, value := range item.raw {
		data[key] = value
	}
	normalized, err := json.Marshal(item)
	if err != nil {
		return err
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(normalized, &fields); err != nil {
		return err
	}
	for key, value := range fields {
		if key == "vpcEndpoint" && item.VPC == "" && len(data[key]) > 0 {
			continue
		}
		data[key] = value
	}
	data["expiresAt"] = []byte("0")
	if !item.Expires.IsZero() {
		data["expiresAt"] = strconv.AppendInt(nil, item.Expires.Unix(), 10)
	}
	encoded, err := json.MarshalIndent(data, "", "  ")
	if err != nil {
		return err
	}
	if err := privatefile.Save(item.path, append(encoded, '\n')); err != nil {
		return err
	}
	if _, found := s.accounts[item.UID]; !found {
		s.order = append(s.order, item.UID)
	}
	item.raw = data
	s.accounts[item.UID] = item
	return nil
}

func reservedID(id string) bool {
	switch strings.ToLower(id) {
	case "settings", "active_realm", "con", "nul", "prn", "aux":
		return true
	}
	return false
}

func (s *accountStore) installationID() (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.deviceID != "" {
		return s.deviceID, nil
	}
	filename := filepath.Join(s.dir, ".installation-id")
	data, err := os.ReadFile(filename)
	if err == nil {
		id := string(bytes.TrimSpace(data))
		if !safeID.MatchString(id) {
			return "", errors.New("invalid installation ID file")
		}
		s.deviceID = id
		return id, nil
	}
	if !errors.Is(err, os.ErrNotExist) {
		return "", err
	}
	id, err := randomUUID()
	if err != nil {
		return "", err
	}
	if err := privatefile.Save(filename, []byte(id+"\n")); err != nil {
		return "", err
	}
	s.deviceID = id
	return id, nil
}

func randomUUID() (string, error) {
	var raw [16]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "", err
	}
	raw[6] = raw[6]&15 | 64
	raw[8] = raw[8]&63 | 128
	return fmt.Sprintf("%x-%x-%x-%x-%x", raw[:4], raw[4:6], raw[6:8], raw[8:10], raw[10:]), nil
}

func randomHex(size int) (string, error) {
	raw := make([]byte, size)
	if _, err := rand.Read(raw); err != nil {
		return "", err
	}
	return hex.EncodeToString(raw), nil
}
