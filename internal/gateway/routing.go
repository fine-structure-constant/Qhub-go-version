package gateway

import (
	"fmt"
	"net/http"
	"path"
	"slices"
	"strings"
)

type endpoint struct {
	method string
	path   string
}

var supportedEndpoints = map[string]endpoint{
	"/v1/models":                {http.MethodGet, "/v1/models"},
	"/v1/chat/completions":      {http.MethodPost, "/v1/chat/completions"},
	"/v1/responses":             {http.MethodPost, "/v1/responses"},
	"/v1/messages":              {http.MethodPost, "/v1/messages"},
	"/v1/messages/count_tokens": {http.MethodPost, "/v1/messages/count_tokens"},
}

func apiEndpoint(input string) (endpoint, bool) {
	spec, found := supportedEndpoints[input]
	if !found {
		spec, found = supportedEndpoints["/v1"+input]
	}
	return spec, found
}

type route struct {
	config routeConfig
	keyIDs map[string]struct{}
	paths  map[string]struct{}
}

type RouteQuery struct {
	KeyID string `json:"key_id"`
	Path  string `json:"path"`
	Model string `json:"model,omitempty"`
	Realm string `json:"realm,omitempty"`
}

type Decision struct {
	Revision  string   `json:"revision"`
	Allowed   bool     `json:"allowed"`
	Rule      string   `json:"rule,omitempty"`
	Realm     string   `json:"realm,omitempty"`
	Upstreams []string `json:"upstreams,omitempty"`
	Reason    string   `json:"reason"`
}

func (c *Config) prepareRoutes() error {
	if len(c.data.Routes) == 0 {
		return fmt.Errorf("configure at least one route")
	}
	seen := make(map[string]struct{}, len(c.data.Routes))
	for _, spec := range c.data.Routes {
		if _, found := seen[spec.ID]; found || !identifier.MatchString(spec.ID) {
			return fmt.Errorf("invalid or duplicate route ID %q", spec.ID)
		}
		seen[spec.ID] = struct{}{}
		if spec.Model == "" {
			spec.Model = "*"
		}
		if _, err := path.Match(spec.Model, ""); err != nil {
			return fmt.Errorf("route %q: invalid model pattern", spec.ID)
		}
		if !validRealm(spec.Realm) {
			return fmt.Errorf("route %q: realm must be cn, intl or empty", spec.ID)
		}
		if len(spec.Upstreams) == 0 {
			return fmt.Errorf("route %q has no upstreams", spec.ID)
		}
		for i, id := range spec.Upstreams {
			if _, found := c.backends[id]; !found || slices.Contains(spec.Upstreams[:i], id) {
				return fmt.Errorf("route %q: unknown or duplicate upstream %q", spec.ID, id)
			}
		}
		item := route{config: spec, keyIDs: make(map[string]struct{}), paths: make(map[string]struct{})}
		for _, id := range spec.Keys {
			if id == "personal" && len(c.data.Keys) == 0 {
				c.legacyPolicy = true
			}
			if _, found := c.keys[id]; !found && !(id == "personal" && c.legacyPolicy) {
				return fmt.Errorf("route %q: unknown key %q", spec.ID, id)
			}
			item.keyIDs[id] = struct{}{}
		}
		for _, name := range spec.Endpoints {
			ep, found := apiEndpoint(name)
			if !found {
				return fmt.Errorf("route %q: unknown endpoint %q", spec.ID, name)
			}
			item.paths[ep.path] = struct{}{}
		}
		c.routes = append(c.routes, item)
	}
	return nil
}

func (c *Config) decide(input RouteQuery) Decision {
	result := Decision{Revision: c.revision, Reason: "no_matching_route"}
	if _, found := c.keys[input.KeyID]; !found {
		result.Reason = "unknown_key"
		return result
	}
	input.KeyID = c.policyKey(input.KeyID)
	for _, rule := range c.routes {
		if !rule.matches(input) {
			continue
		}
		spec := rule.config
		result.Rule = spec.ID
		if spec.Realm != "" && input.Realm != "" && spec.Realm != input.Realm {
			result.Realm, result.Reason = spec.Realm, "realm_conflicts_with_route"
			return result
		}
		result.Allowed = true
		result.Upstreams = spec.Upstreams
		switch {
		case spec.Realm != "":
			result.Realm, result.Reason = spec.Realm, "route_realm"
		case input.Realm != "":
			result.Realm, result.Reason = input.Realm, "requested_realm"
		default:
			result.Reason = "upstream_auto_realm"
		}
		return result
	}
	return result
}

func (r route) matches(input RouteQuery) bool {
	if _, found := r.keyIDs[input.KeyID]; len(r.keyIDs) > 0 && !found {
		return false
	}
	if _, found := r.paths[input.Path]; len(r.paths) > 0 && !found {
		return false
	}
	if r.config.Model == "*" {
		return true
	}
	matched, _ := path.Match(strings.ToLower(r.config.Model), strings.ToLower(input.Model))
	return matched
}

func validRealm(realm string) bool {
	return realm == "" || realm == "cn" || realm == "intl"
}
