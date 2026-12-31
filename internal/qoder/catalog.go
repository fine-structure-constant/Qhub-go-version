package qoder

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"time"

	assets "qoderhub"
)

type model struct {
	Key          string          `json:"key"`
	Name         string          `json:"display_name"`
	Enabled      *bool           `json:"enable"`
	Vision       bool            `json:"is_vl"`
	Reasoning    bool            `json:"is_reasoning"`
	InputTokens  int             `json:"max_input_tokens"`
	OutputTokens int             `json:"max_output_tokens"`
	Context      json.RawMessage `json:"context_config"`
	defaults     ModelDefaults
	PriceFactor  *float64        `json:"price_factor"`
	Thinking     json.RawMessage `json:"thinking_config"`
}

type catalogSnapshot struct {
	values  []model
	at      time.Time
	loading chan struct{}
}

// The upstream has used both snake_case and camelCase for token limits.
func (m *model) UnmarshalJSON(data []byte) error {
	type plain model
	v := struct {
		*plain
		Input  int `json:"maxInputTokens"`
		Output int `json:"maxOutputTokens"`
	}{plain: (*plain)(m)}
	if err := json.Unmarshal(data, &v); err != nil {
		return err
	}
	if m.InputTokens == 0 {
		m.InputTokens = v.Input
	}
	if m.OutputTokens == 0 {
		m.OutputTokens = v.Output
	}
	return nil
}

func builtinCatalogs() (map[string][]model, error) {
	all := make(map[string][]model)
	for _, realm := range []string{"cn", "intl"} {
		file, err := assets.Catalogs.ReadFile("qoder_catalog_" + realm + ".json")
		if err != nil {
			return nil, err
		}
		var rows []model
		if err := json.Unmarshal(file, &rows); err != nil {
			return nil, err
		}
		all[realm] = rows
	}
	return all, nil
}

func (p *Provider) models(realm string) []model {
	p.mu.Lock()
	defer p.mu.Unlock()
	live := p.live[realm].values
	result := make([]model, 0, len(live)+len(p.catalogs[realm]))
	seen := make(map[string]bool)
	for _, list := range [][]model{live, p.catalogs[realm]} {
		for _, m := range list {
			if m.Key != "" && !seen[m.Key] {
				seen[m.Key] = true
				m.defaults = p.defaults[realm+"/"+m.Key]
				result = append(result, m)
			}
		}
	}
	return result
}

func (p *Provider) lookup(realm, name string) model {
	for _, row := range p.models(realm) {
		if strings.EqualFold(row.Key, name) || strings.EqualFold(row.Name, name) {
			return row
		}
	}
	return model{}
}

func (p *Provider) knownModel(realm, name string) bool {
	return p.lookup(realm, name).Key != ""
}

func (p *Provider) refreshCatalog(ctx context.Context, realm string) {
	p.mu.Lock()
	previous := p.live[realm]
	if previous.loading != nil {
		p.mu.Unlock()
		select {
		case <-previous.loading:
		case <-ctx.Done():
		}
		return
	}
	if time.Since(previous.at) < 5*time.Minute {
		p.mu.Unlock()
		return
	}
	done := make(chan struct{})
	p.live[realm] = catalogSnapshot{values: previous.values, loading: done}
	p.mu.Unlock()
	// A login or token refresh may make the first live catalog available
	// on the next call. Don't start the cache TTL until a fetch is attempted.
	next := previous
	defer func() {
		p.mu.Lock()
		p.live[realm] = next
		close(done)
		p.mu.Unlock()
	}()
	for _, a := range p.store.snapshot() {
		if a.Realm != realm || !a.Enabled || a.VPC != "" || !usableToken(a, time.Now()) {
			continue
		}
		ep := p.regions[realm]
		var result struct {
			Models []model `json:"qcode"`
		}
		short, cancel := context.WithTimeout(ctx, 2*time.Second)
		err := p.accountJSON(short, http.MethodGet, ep.gateway+"/qsvr/api/v3/model/list?categories=qcode", a.AccessToken, nil, &result)
		cancel()
		if ctx.Err() == nil {
			next.at = time.Now()
		}
		if err == nil && len(result.Models) > 0 {
			// The live endpoint can omit individual capability fields. Match
			// on both identity fields, as Qoder sometimes reuses a model key.
			for i := range result.Models {
				m := &result.Models[i]
				for _, base := range p.catalogs[realm] {
					if m.Key != base.Key || m.Name != "" && !strings.EqualFold(m.Name, base.Name) {
						continue
					}
					if m.Name == "" {
						m.Name = base.Name
					}
					if m.InputTokens == 0 {
						m.InputTokens = base.InputTokens
					}
					if m.OutputTokens == 0 {
						m.OutputTokens = base.OutputTokens
					}
					if len(m.Context) == 0 || string(m.Context) == "null" {
						m.Context = base.Context
					}
					if len(m.Thinking) == 0 || string(m.Thinking) == "null" {
						m.Thinking = base.Thinking
					}
					break
				}
			}
			next.values = result.Models
		}
		return
	}
}

type ModelView struct {
	ID          string   `json:"id"`
	Key         string   `json:"key"`
	Vision      bool     `json:"vision"`
	Reasoning   bool     `json:"reasoning"`
	PriceFactor *float64 `json:"price_factor"`
	ModelFeatures
}

func (m model) publicID() string {
	if m.Key == "auto" || m.Name == "" {
		return m.Key
	}
	return m.Name
}

func (p *Provider) Catalog(ctx context.Context, realm string) []ModelView {
	p.refreshCatalog(ctx, realm)
	result := make([]ModelView, 0)
	seen := make(map[string]bool)
	for _, m := range p.models(realm) {
		name := m.publicID()
		if seen[name] || m.Enabled != nil && !*m.Enabled {
			continue
		}
		seen[name] = true
		result = append(result, ModelView{
			ID: name, Key: m.Key, Vision: m.Vision, Reasoning: m.Reasoning,
			PriceFactor: m.PriceFactor, ModelFeatures: m.features(),
		})
	}
	return result
}

func (p *Provider) listModels(ctx context.Context, in Input) *http.Response {
	realms := []string{in.Realm}
	if in.Realm == "" {
		realms = []string{p.settings.DefaultRealm}
		if in.Query.Get("merge_realms") == "1" {
			realms = append(realms, otherRealm(realms[0]))
		}
	}
	type entry struct {
		ID      string `json:"id"`
		Object  string `json:"object"`
		Owner   string `json:"owned_by"`
		Created int    `json:"created"`
		ModelFeatures
	}
	result := make([]entry, 0)
	seen := make(map[string]bool)
	for _, realm := range realms {
		for _, m := range p.Catalog(ctx, realm) {
			name := m.ID
			if seen[name] {
				continue
			}
			seen[name] = true
			result = append(result, entry{ID: name, Object: "model", Owner: "qoder", ModelFeatures: m.ModelFeatures})
		}
	}
	return jsonResponse(http.StatusOK, realms[0], map[string]any{"object": "list", "data": result})
}
