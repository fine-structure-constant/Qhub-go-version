package qoder

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
)

type APIError struct {
	Status int
	Detail string
}

func (e *APIError) Error() string { return e.Detail }

type Settings struct {
	DefaultsFile string `json:"-"`
	AccountsDir  string `json:"accounts_dir"`
	DefaultRealm string `json:"default_realm"`
}

type endpointSet struct {
	website, accounts, gateway, clientID, redirect string
}

type Provider struct {
	settings Settings
	store    *accountStore
	client   *http.Client
	regions  map[string]endpointSet
	authGate chan struct{}

	mu        sync.Mutex
	logins    map[string]*loginAttempt
	affinity  map[string]binding
	cursors   map[string]uint64
	weights   map[string]map[string]float64
	cooldown  map[string]time.Time
	refreshAt map[string]time.Time
	plan      schedule
	catalogs  map[string][]model
	live      map[string]catalogSnapshot
	defaults  map[string]ModelDefaults
}

func New(settings Settings) (*Provider, error) {
	if settings.DefaultRealm == "" {
		settings.DefaultRealm = "cn"
	}
	if settings.DefaultRealm != "cn" && settings.DefaultRealm != "intl" {
		return nil, errors.New("Qoder default_realm must be cn or intl")
	}
	store, err := openAccounts(settings.AccountsDir)
	if err != nil {
		return nil, fmt.Errorf("open Qoder account directory: %w", err)
	}
	catalogs, err := builtinCatalogs()
	if err != nil {
		return nil, err
	}
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.DialContext = (&net.Dialer{Timeout: 6 * time.Second, KeepAlive: 30 * time.Second}).DialContext
	transport.MaxIdleConnsPerHost = 8
	transport.ResponseHeaderTimeout = 5 * time.Minute
	transport.DisableCompression = true
	p := &Provider{
		settings: settings, store: store, catalogs: catalogs,
		client: &http.Client{Transport: transport, CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		}},
		regions: map[string]endpointSet{
			"cn":   {"https://qoder.com.cn", "https://openapi.qoder.com.cn", "https://gateway.qoder.com.cn", "1c5e33e1-364d-4ce6-b02c-acaa81274a5c", "qoder-work-cn://"},
			"intl": {"https://qoder.com", "https://api.qoder.sh", "https://api.qoder.sh", "e883ade2-e6e3-4d6d-adf7-f92ceff5fdcb", ""},
		},
		authGate: make(chan struct{}, 1), logins: make(map[string]*loginAttempt),
		affinity: make(map[string]binding), cursors: make(map[string]uint64), weights: make(map[string]map[string]float64),
		cooldown: make(map[string]time.Time), refreshAt: make(map[string]time.Time),
		live: make(map[string]catalogSnapshot),
	}
	if err := p.loadDefaults(); err != nil {
		return nil, err
	}
	if err := p.ReloadSchedule(); err != nil {
		return nil, err
	}
	return p, nil
}

func (p *Provider) CloseIdleConnections() { p.client.CloseIdleConnections() }

var validVPC = regexp.MustCompile(`^[a-z0-9](?:[a-z0-9-]{0,60}[a-z0-9])?$`)

func (p *Provider) endpoints(realm, vpc string) (endpointSet, error) {
	region, found := p.regions[realm]
	if !found {
		return endpointSet{}, &APIError{400, "unknown Qoder realm"}
	}
	if vpc == "" {
		return region, nil
	}
	const suffix = ".vpc.qoder.com.cn"
	instance := strings.ToLower(vpc)
	if strings.HasSuffix(instance, suffix) {
		instance = strings.TrimSuffix(instance, suffix)
		instance = strings.TrimSuffix(strings.TrimSuffix(instance, "-openapi"), "-gateway")
	}
	if realm != "cn" || !validVPC.MatchString(instance) {
		return endpointSet{}, &APIError{400, "invalid Qoder VPC instance"}
	}
	region.website = "https://" + instance + suffix
	region.accounts = "https://" + instance + "-openapi" + suffix
	region.gateway = "https://" + instance + "-gateway" + suffix
	return region, nil
}

func (p *Provider) accountJSON(ctx context.Context, method, uri, token string, input any, result any) error {
	call, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	var body io.Reader
	if input != nil {
		data, err := json.Marshal(input)
		if err != nil {
			return err
		}
		body = bytes.NewReader(data)
	}
	req, err := http.NewRequestWithContext(call, method, uri, body)
	if err != nil {
		return err
	}
	req.Header.Set("Accept", "application/json")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := p.client.Do(req)
	if err != nil {
		return &APIError{502, "Qoder authorization service is unreachable"}
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return &APIError{resp.StatusCode, "Qoder authorization service returned HTTP " + strconv.Itoa(resp.StatusCode)}
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(result); err != nil {
		return &APIError{502, "invalid response from Qoder authorization service"}
	}
	return nil
}

type Input struct {
	Path, Realm, Tenant string
	PolicyKey           string
	Meter               *Meter
	Query               url.Values
	Headers             http.Header
	Body                []byte
}

func (p *Provider) Health() map[string]any {
	accounts := p.Accounts()
	ready := 0
	for _, a := range accounts {
		if a.Ready {
			ready++
		}
	}
	return map[string]any{
		"ok": true, "realm": p.settings.DefaultRealm, "accounts": len(accounts),
		"accounts_ready": ready, "accounts_dir": p.settings.AccountsDir, "skipped_files": p.store.skipped,
		"schedule": p.scheduleInfo(),
	}
}

func (p *Provider) Accounts() []AccountView {
	accounts := p.store.snapshot()
	rows := make([]AccountView, 0, len(accounts))
	now := time.Now()
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, a := range accounts {
		row := AccountView{ID: a.UID, Name: a.Nickname, Group: a.Group, Realm: a.Realm, Source: a.Source, Enabled: a.Enabled}
		row.Balance, row.BalanceAt = a.creditBalance()
		row.Quota = a.quota
		if row.Quota == nil {
			row.Quota = savedQuota(a.raw["credits"])
		}
		if !a.Expires.IsZero() {
			exp := a.Expires
			row.Expires = &exp
		}
		switch {
		case !a.Enabled:
			row.Issues = "disabled"
		case now.Before(p.cooldown[a.UID]):
			row.Issues = "cooldown"
		case !usableToken(a, now) && a.RefreshToken == "" && a.PAT == "":
			row.Issues = "authorization_required"
		default:
			row.Ready = true
		}
		rows = append(rows, row)
	}
	return rows
}
