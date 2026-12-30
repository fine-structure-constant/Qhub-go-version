package qoder

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

type loginAttempt struct {
	realm, vpc, verifier, nonce string
	expires                     time.Time
	polling                     bool
	nextPoll                    time.Time
}

type Grant struct {
	State string `json:"state"`
	URL   string `json:"url"`
}

type tokenReply struct {
	Token       string          `json:"token"`
	DeviceToken string          `json:"device_token"`
	Refresh     string          `json:"refresh_token"`
	UID         json.RawMessage `json:"user_id"`
	ExpiresIn   json.RawMessage `json:"expires_in"`
	ExpiresAt   json.RawMessage `json:"expires_at"`
}

func (t tokenReply) access() string {
	if t.Token != "" {
		return t.Token
	}
	return t.DeviceToken
}

func (t tokenReply) expiry(source string) time.Time {
	if n, err := strconv.ParseInt(strings.Trim(string(t.ExpiresIn), `"`), 10, 64); err == nil && n > 0 && n < 400*86400*1000 {
		return time.Now().Add(time.Duration(n) * time.Millisecond)
	}
	if value := expiry(t.ExpiresAt); !value.IsZero() {
		return value
	}
	if source == "oauth" {
		return time.Now().Add(30 * 24 * time.Hour)
	}
	return time.Now().Add(24 * time.Hour)
}

func (p *Provider) StartLogin(realm, vpc string) (Grant, error) {
	ep, err := p.endpoints(realm, vpc)
	if err != nil {
		return Grant{}, err
	}
	device, err := p.store.installationID()
	if err != nil {
		return Grant{}, err
	}
	verifier, err := randomHex(32)
	if err != nil {
		return Grant{}, err
	}
	nonce, err := randomUUID()
	if err != nil {
		return Grant{}, err
	}
	if realm == "intl" {
		nonce = strings.ReplaceAll(nonce, "-", "")
	}
	state, err := randomHex(24)
	if err != nil {
		return Grant{}, err
	}
	sum := sha256.Sum256([]byte(verifier))
	query := url.Values{
		"machine_id": {device}, "client_id": {ep.clientID}, "nonce": {nonce},
		"challenge_method": {"S256"}, "challenge": {base64.RawURLEncoding.EncodeToString(sum[:])},
	}
	if ep.redirect != "" {
		query.Set("redirect_uri", ep.redirect)
	}
	now := time.Now()
	p.mu.Lock()
	defer p.mu.Unlock()
	for id, attempt := range p.logins {
		if now.After(attempt.expires) {
			delete(p.logins, id)
		}
	}
	if len(p.logins) >= 12 {
		return Grant{}, &APIError{429, "too many outstanding Qoder login attempts"}
	}
	p.logins[state] = &loginAttempt{realm: realm, vpc: vpc, verifier: verifier, nonce: nonce, expires: now.Add(10 * time.Minute)}
	return Grant{State: state, URL: ep.website + "/device/selectAccounts?" + query.Encode()}, nil
}

func (p *Provider) PollLogin(ctx context.Context, state string) (string, error) {
	p.mu.Lock()
	attempt := p.logins[state]
	if attempt == nil || time.Now().After(attempt.expires) {
		delete(p.logins, state)
		p.mu.Unlock()
		return "", &APIError{404, "Qoder login attempt expired or unknown"}
	}
	if attempt.polling || time.Now().Before(attempt.nextPoll) {
		p.mu.Unlock()
		return "pending", nil
	}
	attempt.polling, attempt.nextPoll = true, time.Now().Add(2*time.Second)
	p.mu.Unlock()
	defer func() {
		p.mu.Lock()
		attempt.polling = false
		p.mu.Unlock()
	}()
	ep, err := p.endpoints(attempt.realm, attempt.vpc)
	if err != nil {
		return "", err
	}
	query := url.Values{"nonce": {attempt.nonce}, "verifier": {attempt.verifier}, "challenge_method": {"S256"}}
	var tokens tokenReply
	err = p.accountJSON(ctx, http.MethodGet, ep.accounts+"/api/v1/deviceToken/poll?"+query.Encode(), "", nil, &tokens)
	var failure *APIError
	if errors.As(err, &failure) && (failure.Status == 404 || failure.Status == 202) {
		return "pending", nil
	}
	if err != nil || tokens.access() == "" {
		return "pending", err
	}
	if err := p.installAccount(ctx, tokens, attempt.realm, attempt.vpc, "oauth", ""); err != nil {
		return "", err
	}
	p.mu.Lock()
	delete(p.logins, state)
	p.mu.Unlock()
	return "authorized", nil
}

func (p *Provider) ImportPAT(ctx context.Context, realm, vpc, pat string) error {
	pat = strings.TrimSpace(pat)
	if !strings.HasPrefix(pat, "pt-") || len(pat) > 4096 {
		return &APIError{400, "expected a Qoder personal access token"}
	}
	ep, err := p.endpoints(realm, vpc)
	if err != nil {
		return err
	}
	var tokens tokenReply
	if err := p.accountJSON(ctx, http.MethodPost, ep.accounts+"/api/v1/jobToken/exchange", "",
		map[string]string{"personal_token": pat}, &tokens); err != nil {
		return err
	}
	return p.installAccount(ctx, tokens, realm, vpc, "pat", pat)
}

func (p *Provider) installAccount(ctx context.Context, tokens tokenReply, realm, vpc, source, pat string) error {
	if tokens.access() == "" {
		return &APIError{502, "Qoder returned no access token"}
	}
	ep, err := p.endpoints(realm, vpc)
	if err != nil {
		return err
	}
	var identity struct {
		ID      json.RawMessage `json:"id"`
		Name    string          `json:"name"`
		Type    string          `json:"user_type"`
		OrgID   json.RawMessage `json:"organization_id"`
		OrgName string          `json:"organization_name"`
	}
	lookupErr := p.accountJSON(ctx, http.MethodGet, ep.accounts+"/api/v1/userinfo", tokens.access(), nil, &identity)
	uid := identifier(identity.ID)
	if uid == "" {
		uid = identifier(tokens.UID)
	}
	if uid == "" {
		if lookupErr != nil {
			return lookupErr
		}
		return &APIError{502, "Qoder did not identify the authorized account"}
	}
	if err := p.lockAuthorization(ctx); err != nil {
		return err
	}
	defer p.unlockAuthorization()
	p.store.mu.Lock()
	defer p.store.mu.Unlock()
	item := p.store.accounts[uid]
	if item.UID != "" && (item.Realm != realm || item.VPC != vpc) {
		return &APIError{409, "this UID is already configured for a different Qoder endpoint"}
	}
	item.UID, item.Realm, item.VPC = uid, realm, vpc
	item.Domain = strings.TrimPrefix(ep.website, "https://")
	item.AccessToken, item.RefreshToken, item.PAT = tokens.access(), tokens.Refresh, pat
	item.Expires, item.Source, item.Enabled = tokens.expiry(source), source, true
	if identity.Name != "" {
		item.Nickname = identity.Name
	}
	if identity.Type != "" {
		item.UserType = identity.Type
	}
	if org := identifier(identity.OrgID); org != "" {
		item.OrgID = org
	}
	if identity.OrgName != "" {
		item.OrgName = identity.OrgName
	}
	return p.store.saveLocked(item)
}

func identifier(raw json.RawMessage) string {
	value := strings.Trim(string(raw), `"`)
	if value == "null" {
		return ""
	}
	return value
}

func (p *Provider) SetAccountEnabled(id string, enabled bool) error {
	p.store.mu.Lock()
	defer p.store.mu.Unlock()
	item, ok := p.store.accounts[id]
	if !ok {
		return &APIError{404, "Qoder account not found"}
	}
	item.Enabled = enabled
	return p.store.saveLocked(item)
}

func usableToken(a account, now time.Time) bool {
	return a.AccessToken != "" && (a.Expires.IsZero() || now.Before(a.Expires))
}

func (p *Provider) lockAuthorization(ctx context.Context) error {
	select {
	case p.authGate <- struct{}{}:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (p *Provider) unlockAuthorization() { <-p.authGate }

func (p *Provider) refreshed(ctx context.Context, id string, force bool) (account, error) {
	if err := p.lockAuthorization(ctx); err != nil {
		return account{}, err
	}
	defer p.unlockAuthorization()
	a, found := p.store.get(id)
	if !found {
		return a, &APIError{404, "Qoder account not found"}
	}
	now := time.Now()
	if !force && usableToken(a, now.Add(time.Minute)) {
		return a, nil
	}
	ep, err := p.endpoints(a.Realm, a.VPC)
	if err != nil {
		return a, err
	}
	p.mu.Lock()
	recentlyTried := now.Before(p.refreshAt[id])
	if !recentlyTried || force {
		p.refreshAt[id] = now.Add(30 * time.Second)
	}
	p.mu.Unlock()
	if recentlyTried && !force {
		if usableToken(a, now) {
			return a, nil
		}
		return a, &APIError{503, "Qoder token refresh is cooling down"}
	}

	var t tokenReply
	source := "pat"
	if strings.HasPrefix(a.RefreshToken, "drt-") {
		source = "oauth"
	}
	if a.RefreshToken != "" {
		path := "/api/v1/jobToken/refresh"
		if source == "oauth" {
			path = "/api/v1/deviceToken/refresh"
		}
		err = p.accountJSON(ctx, http.MethodPost, ep.accounts+path, "", map[string]string{"refresh_token": a.RefreshToken}, &t)
	}
	if (err != nil || t.access() == "") && source != "oauth" && a.PAT != "" {
		t = tokenReply{}
		err = p.accountJSON(ctx, http.MethodPost, ep.accounts+"/api/v1/jobToken/exchange", "", map[string]string{"personal_token": a.PAT}, &t)
	}
	if err != nil || t.access() == "" {
		if !force && usableToken(a, now) {
			return a, nil
		}
		if err != nil {
			return a, err
		}
		return a, &APIError{503, "Qoder account needs authorization"}
	}
	p.store.mu.Lock()
	defer p.store.mu.Unlock()
	current := p.store.accounts[id]
	current.AccessToken, current.Expires = t.access(), t.expiry(source)
	if t.Refresh != "" {
		current.RefreshToken = t.Refresh
	}
	if err := p.store.saveLocked(current); err != nil {
		return a, err
	}
	return current, nil
}

func (p *Provider) Refresh(ctx context.Context, id string) error {
	_, err := p.refreshed(ctx, id, true)
	return err
}

func (p *Provider) Run(ctx context.Context) {
	ticks := time.NewTicker(time.Minute)
	defer ticks.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticks.C:
			for _, a := range p.store.snapshot() {
				if ctx.Err() != nil {
					return
				}
				if a.Enabled && (a.RefreshToken != "" || a.PAT != "") && !usableToken(a, time.Now().Add(time.Minute)) {
					_, _ = p.refreshed(ctx, a.UID, false)
				}
			}
		}
	}
}
