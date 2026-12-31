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
	Key         string          `json:"key"`
	Name        string          `json:"display_name"`
	Enabled     *bool           `json:"enable"`
	Vision      bool            `json:"is_vl"`
	Reasoning   bool            `json:"is_reasoning"`
	InputTokens int             `json:"max_input_tokens"`
	PriceFactor *float64        `json:"price_factor"`
	Thinking    json.RawMessage `json:"thinking_config"`
}

type catalogSnapshot struct {
	values []model
	at     time.Time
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
	if time.Since(previous.at) < 5*time.Minute {
		p.mu.Unlock()
		return
	}
	p.live[realm] = catalogSnapshot{previous.values, time.Now()}
	p.mu.Unlock()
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
		if err == nil && len(result.Models) > 0 {
			p.mu.Lock()
			p.live[realm] = catalogSnapshot{result.Models, time.Now()}
			p.mu.Unlock()
		}
		return
	}
}

type ModelView struct {
	ID          string   `json:"id"`
	Key         string   `json:"key"`
	Vision      bool     `json:"vision"`
	Reasoning   bool     `json:"reasoning"`
	InputTokens int      `json:"max_input_tokens"`
	PriceFactor *float64 `json:"price_factor"`
	Efforts     []string `json:"reasoning_efforts,omitempty"`
}

// Only publish levels declared by the selected regional catalog. A
// reasoning-capable model may support a switch but no intensity levels.
func (m model) efforts() []string {
	var cfg struct {
		Disabled *struct{} `json:"disabled"`
		Enabled  struct {
			Efforts map[string]json.RawMessage `json:"efforts"`
		} `json:"enabled"`
	}
	if json.Unmarshal(m.Thinking, &cfg) != nil {
		return nil
	}
	var levels []string
	if cfg.Disabled != nil {
		levels = append(levels, "none")
	}
	for _, level := range []string{"minimal", "low", "medium", "high", "xhigh", "max"} {
		if _, ok := cfg.Enabled.Efforts[level]; ok {
			levels = append(levels, level)
		}
	}
	return levels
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
			InputTokens: m.InputTokens, PriceFactor: m.PriceFactor, Efforts: m.efforts(),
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
	result := make([]map[string]any, 0)
	seen := make(map[string]bool)
	for _, realm := range realms {
		for _, m := range p.Catalog(ctx, realm) {
			name := m.ID
			if seen[name] {
				continue
			}
			seen[name] = true
			entry := map[string]any{"id": name, "object": "model", "owned_by": "qoder", "created": 0}
			if m.InputTokens > 0 {
				entry["max_input_tokens"] = m.InputTokens
			}
			if len(m.Efforts) > 0 {
				entry["reasoning_efforts"] = m.Efforts
			}
			result = append(result, entry)
		}
	}
	return jsonResponse(http.StatusOK, realms[0], map[string]any{"object": "list", "data": result})
}
