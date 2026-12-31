package qoder

import (
	"encoding/json"
	"errors"
	"maps"
	"os"
	"slices"
	"strconv"
	"strings"

	"qoderhub/internal/privatefile"
)

// ModelDefaults are scoped to a regional upstream key, never a client alias.
// Zero selects the largest published tier. Empty effort leaves Qoder in charge.
type ModelDefaults struct {
	Context int    `json:"context,omitempty"`
	Effort  string `json:"effort,omitempty"`
}

type ModelFeatures struct {
	InputTokens   int           `json:"max_input_tokens,omitempty"`
	OutputTokens  int           `json:"max_output_tokens,omitempty"`
	CatalogInput  int           `json:"catalog_max_input_tokens,omitempty"`
	ContextLength int           `json:"context_length,omitempty"`
	Windows       []int         `json:"context_windows,omitempty"`
	Labels        []string      `json:"context_window_labels,omitempty"`
	CatalogWindow string        `json:"context_window_default,omitempty"`
	Efforts       []string      `json:"reasoning_efforts,omitempty"`
	CatalogEffort string        `json:"reasoning_default_effort,omitempty"`
	Defaults      ModelDefaults `json:"gateway_defaults"`
}

type windowTier struct {
	Count   int  `json:"token_count"`
	Default bool `json:"is_default"`
}

var effortOrder = []string{"minimal", "low", "medium", "high", "xhigh", "max"}

func (m model) features() ModelFeatures {
	f := ModelFeatures{CatalogInput: m.InputTokens, InputTokens: m.InputTokens, OutputTokens: m.OutputTokens}
	var windows map[string]windowTier
	if json.Unmarshal(m.Context, &windows) == nil {
		for label, tier := range windows {
			if tier.Count > 0 && label != "" && len(label) <= 24 {
				f.Labels = append(f.Labels, label)
			}
		}
		slices.SortFunc(f.Labels, func(a, b string) int {
			if windows[a].Count == windows[b].Count {
				return strings.Compare(a, b)
			}
			return windows[a].Count - windows[b].Count
		})
		for _, label := range f.Labels {
			tier := windows[label]
			f.Windows = append(f.Windows, tier.Count)
			if tier.Default {
				f.CatalogWindow = label
			}
			f.InputTokens = tier.Count
		}
	}
	var cfg struct {
		Disabled *struct {
			Default bool `json:"is_default"`
		} `json:"disabled"`
		Enabled struct {
			Efforts map[string]struct {
				Default bool `json:"is_default"`
			} `json:"efforts"`
		} `json:"enabled"`
	}
	if json.Unmarshal(m.Thinking, &cfg) == nil {
		if cfg.Disabled != nil {
			f.Efforts = append(f.Efforts, "none")
			if cfg.Disabled.Default {
				f.CatalogEffort = "none"
			}
		}
		for _, level := range effortOrder {
			if e, ok := cfg.Enabled.Efforts[level]; ok {
				f.Efforts = append(f.Efforts, level)
				if e.Default && f.CatalogEffort == "" {
					f.CatalogEffort = level
				}
			}
		}
	}
	// A changed live catalog may have withdrawn a previously selected tier.
	if slices.Contains(f.Windows, m.defaults.Context) {
		f.InputTokens = m.defaults.Context
		f.Defaults.Context = m.defaults.Context
	}
	if slices.Contains(f.Efforts, m.defaults.Effort) {
		f.Defaults.Effort = m.defaults.Effort
	}
	f.ContextLength = f.InputTokens
	return f
}

func (f ModelFeatures) contextFor(header string) (int, error) {
	header = strings.TrimSpace(header)
	if header == "" {
		return f.InputTokens, nil
	}
	for i, label := range f.Labels {
		if strings.EqualFold(header, label) || header == strconv.Itoa(f.Windows[i]) {
			return f.Windows[i], nil
		}
	}
	if len(f.Windows) == 0 && f.InputTokens > 0 && header == strconv.Itoa(f.InputTokens) {
		return f.InputTokens, nil
	}
	return 0, &APIError{400, "unsupported X-QD-Context for this model; see context_windows in /v1/models"}
}

func (m model) deepSeek() bool {
	return m.Key == "dfmodel" || m.Key == "dmodel" || strings.HasPrefix(strings.ToLower(m.Name), "deepseek")
}

func (f ModelFeatures) effortFor(requested string, deepSeek bool) (string, error) {
	if requested == "" {
		return f.Defaults.Effort, nil
	}
	if requested == "enabled" {
		// An explicit on switch takes precedence over a saved off setting.
		for _, e := range []string{f.Defaults.Effort, f.CatalogEffort} {
			if e != "" && e != "none" {
				return e, nil
			}
		}
		for _, e := range f.Efforts {
			if e != "none" {
				return e, nil
			}
		}
		return "", nil
	}
	if requested == "ultra" && deepSeek {
		requested = "max"
	}
	if requested != "none" && !slices.Contains(effortOrder, requested) {
		return "", &APIError{400, "invalid reasoning_effort; see reasoning_efforts in /v1/models"}
	}
	if len(f.Efforts) == 0 || slices.Contains(f.Efforts, requested) {
		return requested, nil
	}
	if requested == "none" {
		return "", &APIError{400, "this model does not offer a thinking-off tier"}
	}
	if deepSeek {
		switch requested {
		case "minimal":
			requested = "low"
		case "medium", "xhigh":
			requested = "high"
		}
	}
	// Closest supported level, breaking ties towards the catalog default.
	// A switch-only model leaves enabling to Qoder. Never map to 'none'.
	want, def := slices.Index(effortOrder, requested), slices.Index(effortOrder, f.CatalogEffort)
	best, score := "", 1000
	for _, candidate := range f.Efforts {
		if candidate == "none" {
			continue
		}
		pos := slices.Index(effortOrder, candidate)
		d := max(pos-want, want-pos)*10 + max(pos-def, def-pos)
		if d < score {
			best, score = candidate, d
		}
	}
	return best, nil
}

func (p *Provider) loadDefaults() error {
	if p.settings.DefaultsFile == "" {
		return nil
	}
	raw, err := os.ReadFile(p.settings.DefaultsFile)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if json.Unmarshal(raw, &p.defaults) != nil || p.defaults == nil {
		return errors.New("invalid Qoder model defaults file")
	}
	return nil
}

func (p *Provider) SetDefaults(realm, key string, defaults ModelDefaults) error {
	m := p.lookup(realm, key)
	if m.Key == "" || m.Key != key || m.Enabled != nil && !*m.Enabled {
		return &APIError{400, "请选择该区域已启用的模型"}
	}
	f := m.features()
	if defaults.Context != 0 && !slices.Contains(f.Windows, defaults.Context) ||
		defaults.Effort != "" && !slices.Contains(f.Efforts, defaults.Effort) {
		return &APIError{400, "模型不支持所选窗口或思考强度，请刷新目录"}
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	next := maps.Clone(p.defaults)
	if next == nil {
		next = make(map[string]ModelDefaults)
	}
	id := realm + "/" + key
	if defaults == (ModelDefaults{}) {
		delete(next, id)
	} else {
		next[id] = defaults
	}
	raw, err := json.MarshalIndent(next, "", "  ")
	if err != nil || privatefile.Save(p.settings.DefaultsFile, append(raw, '\n')) != nil {
		return &APIError{500, "无法保存模型设置，请检查配置目录写入权限"}
	}
	p.defaults = next
	return nil
}
