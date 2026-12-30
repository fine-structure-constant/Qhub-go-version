package gateway

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"embed"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"

	"qoderhub/internal/qoder"
)

//go:embed ui/*
var dashboard embed.FS

type requestTrace struct {
	ID          uint64    `json:"id"`
	Time        time.Time `json:"time"`
	Path        string    `json:"path"`
	KeyID       string    `json:"key_id"`
	Revision    string    `json:"revision"`
	Model       string    `json:"model,omitempty"`
	Route       string    `json:"route,omitempty"`
	Realm       string    `json:"realm,omitempty"`
	ActualRealm string    `json:"actual_realm,omitempty"`
	Reason      string    `json:"reason,omitempty"`
	Upstream    string    `json:"upstream,omitempty"`
	Attempts    int       `json:"attempts"`
	Status      int       `json:"status"`
	Outcome     string    `json:"outcome"`
	HeaderMS    *int64    `json:"header_ms,omitempty"`
	ElapsedMS   int64     `json:"elapsed_ms"`
}

type activity struct {
	mu     sync.Mutex
	rows   [100]requestTrace
	total  uint64
	failed uint64
}

func (a *activity) add(row requestTrace) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.rows[a.total%uint64(len(a.rows))] = row
	a.total++
	if row.Status >= 400 || row.Outcome != "http_complete" {
		a.failed++
	}
}

func (a *activity) snapshot() (uint64, uint64, []requestTrace) {
	a.mu.Lock()
	defer a.mu.Unlock()
	rows := make([]requestTrace, min(a.total, uint64(len(a.rows))))
	for i := range rows {
		rows[i] = a.rows[(a.total-1-uint64(i))%uint64(len(a.rows))]
	}
	return a.total, a.failed, rows
}

func traceID(id uint64) string { return strconv.FormatUint(id, 10) }

func (g *Gateway) Admin() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /{$}", serveAsset("index.html", "text/html; charset=utf-8"))
	mux.HandleFunc("GET /app.js", serveAsset("app.js", "text/javascript; charset=utf-8"))
	mux.HandleFunc("GET /app.css", serveAsset("app.css", "text/css; charset=utf-8"))
	mux.HandleFunc("GET /admin/status", g.withAdmin(g.status))
	mux.HandleFunc("POST /admin/preview", g.withAdmin(g.preview))
	mux.HandleFunc("POST /admin/reload", g.withAdmin(g.reloadConfig))
	mux.HandleFunc("GET /admin/probe", g.withAdmin(g.probe))
	mux.HandleFunc("GET /admin/qoder/accounts", g.withAdmin(g.qoderAccounts))
	mux.HandleFunc("POST /admin/qoder/authorize", g.withAdmin(g.qoderAction))
	mux.HandleFunc("POST /admin/qoder/poll", g.withAdmin(g.qoderAction))
	mux.HandleFunc("POST /admin/qoder/pat", g.withAdmin(g.qoderAction))
	mux.HandleFunc("POST /admin/qoder/account", g.withAdmin(g.qoderAction))
	return mux
}

func (g *Gateway) Combined() http.Handler {
	prefix := g.config.Load().AdminPath()
	admin := http.StripPrefix(prefix, g.Admin())
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.RawPath == "" {
			if r.URL.Path == prefix {
				http.Redirect(w, r, prefix+"/", http.StatusTemporaryRedirect)
				return
			}
			if strings.HasPrefix(r.URL.Path, prefix+"/") {
				admin.ServeHTTP(w, r)
				return
			}
		}
		g.servePublic(w, r)
	})
}

func serveAsset(filename, contentType string) http.HandlerFunc {
	contents, err := dashboard.ReadFile("ui/" + filename)
	if err != nil {
		panic(err)
	}
	return func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", contentType)
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Content-Security-Policy", "default-src 'none'; script-src 'self'; style-src 'self'; connect-src 'self'; base-uri 'none'; frame-ancestors 'none'")
		_, _ = w.Write(contents)
	}
}

func (g *Gateway) withAdmin(handler func(http.ResponseWriter, *http.Request, *Config)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		cfg := g.config.Load()
		actual := sha256.Sum256([]byte(suppliedKey(r.Header)))
		if subtle.ConstantTimeCompare(actual[:], cfg.adminKey[:]) != 1 {
			jsonReply(w, http.StatusUnauthorized, map[string]string{"error": "invalid admin key"})
			return
		}
		handler(w, r, cfg)
	}
}

func (g *Gateway) status(w http.ResponseWriter, _ *http.Request, cfg *Config) {
	total, failed, rows := g.activity.snapshot()
	rules := make([]routeConfig, 0, len(cfg.routes))
	for _, rule := range cfg.routes {
		rules = append(rules, rule.config)
	}
	jsonReply(w, http.StatusOK, map[string]any{
		"runtime": map[string]any{
			"go": runtime.Version(), "os": runtime.GOOS, "arch": runtime.GOARCH,
			"started_at": g.started.UTC(), "inflight": g.inflight.Load(),
			"requests": total, "errors": failed,
		},
		"config": map[string]any{
			"source": cfg.path, "revision": cfg.revision,
			"listen": cfg.PublicAddr(), "admin_listen": cfg.AdminAddr(),
			"admin_path": cfg.AdminPath(), "secrets_file": cfg.data.SecretsFile,
			"max_inflight": cfg.data.MaxInflight, "max_body_mib": cfg.data.MaxBodyMiB,
			"request_timeout": cfg.data.Timeout, "upstreams": cfg.data.Upstreams,
			"admin_key_env": cfg.data.AdminKeyEnv, "keys": cfg.data.Keys, "routes": rules,
		},
		"recent": rows, "native_qoder": cfg.native != nil,
	})
}

func (g *Gateway) preview(w http.ResponseWriter, r *http.Request, cfg *Config) {
	var query RouteQuery
	body := http.MaxBytesReader(w, r.Body, 4096)
	defer body.Close()
	decoder := json.NewDecoder(body)
	decoder.DisallowUnknownFields()
	if decoder.Decode(&query) != nil || decoder.Decode(new(any)) != io.EOF {
		jsonReply(w, http.StatusBadRequest, map[string]string{"error": "invalid preview request"})
		return
	}
	ep, ok := apiEndpoint(query.Path)
	if !ok || !validRealm(query.Realm) || !validModel(query.Model) {
		jsonReply(w, http.StatusBadRequest, map[string]string{"error": "invalid endpoint, model or realm"})
		return
	}
	query.Path = ep.path
	query.Model = effectiveModel(ep, query.Model)
	jsonReply(w, http.StatusOK, cfg.decide(query))
}

func (g *Gateway) reloadConfig(w http.ResponseWriter, _ *http.Request, requested *Config) {
	g.reload.Lock()
	defer g.reload.Unlock()
	current := g.config.Load()
	if current != requested {
		jsonReply(w, http.StatusConflict, map[string]string{"error": "configuration changed, refresh and retry"})
		return
	}
	next, err := LoadConfig(current.path)
	if err == nil && (current.PublicAddr() != next.PublicAddr() || current.AdminAddr() != next.AdminAddr() ||
		current.AdminPath() != next.AdminPath()) {
		err = errors.New("listener address or dashboard path changes require a restart")
	}
	if err == nil && (current.data.Qoder != next.data.Qoder || (current.native == nil) != (next.native == nil)) {
		err = errors.New("native Qoder provider settings require a restart")
	}
	if err == nil && current.native != nil {
		err = current.native.ReloadSchedule()
		next.native = current.native
	}
	if err != nil {
		jsonReply(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	g.config.Store(next)
	jsonReply(w, http.StatusOK, map[string]string{"revision": next.revision})
}

func (g *Gateway) probe(w http.ResponseWriter, r *http.Request, cfg *Config) {
	id := r.URL.Query().Get("id")
	item, ok := cfg.backends[id]
	if !ok {
		jsonReply(w, http.StatusNotFound, map[string]string{"error": "unknown upstream"})
		return
	}
	if item.native {
		jsonReply(w, http.StatusOK, cfg.native.Health())
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 4*time.Second)
	defer cancel()
	target := *item.origin
	target.Path = "/health"
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target.String(), nil)
	if err != nil {
		jsonReply(w, http.StatusBadGateway, map[string]string{"error": "invalid health request"})
		return
	}
	req.Header.Set("Authorization", "Bearer "+item.secret)
	resp, err := g.client.Do(req)
	if err != nil {
		jsonReply(w, http.StatusBadGateway, map[string]string{"error": "upstream health endpoint unreachable"})
		return
	}
	defer resp.Body.Close()
	var health struct {
		OK            bool   `json:"ok"`
		Realm         string `json:"realm"`
		Version       string `json:"version"`
		Accounts      *int   `json:"accounts"`
		AccountsReady *int   `json:"accounts_ready"`
	}
	if resp.StatusCode != http.StatusOK || json.NewDecoder(io.LimitReader(resp.Body, 64<<10)).Decode(&health) != nil {
		jsonReply(w, http.StatusBadGateway, map[string]string{"error": "upstream did not report health"})
		return
	}
	jsonReply(w, http.StatusOK, health)
}

func (g *Gateway) qoderAccounts(w http.ResponseWriter, r *http.Request, cfg *Config) {
	if cfg.native == nil {
		jsonReply(w, http.StatusNotFound, map[string]string{"error": "native Qoder provider is not configured"})
		return
	}
	jsonReply(w, http.StatusOK, map[string]any{"accounts": cfg.native.Accounts(), "health": cfg.native.Health()})
}

func (g *Gateway) qoderAction(w http.ResponseWriter, r *http.Request, cfg *Config) {
	if cfg.native == nil {
		jsonReply(w, http.StatusNotFound, map[string]string{"error": "native Qoder provider is not configured"})
		return
	}
	var input struct {
		Realm   string `json:"realm"`
		VPC     string `json:"vpc"`
		State   string `json:"state"`
		PAT     string `json:"pat"`
		ID      string `json:"id"`
		Enabled *bool  `json:"enabled"`
		Refresh bool   `json:"refresh"`
	}
	body := http.MaxBytesReader(w, r.Body, 8192)
	defer body.Close()
	reader := json.NewDecoder(body)
	reader.DisallowUnknownFields()
	if reader.Decode(&input) != nil || reader.Decode(new(any)) != io.EOF {
		jsonReply(w, http.StatusBadRequest, map[string]string{"error": "invalid account operation"})
		return
	}
	var err error
	var result any = map[string]bool{"ok": true}
	switch r.URL.Path {
	case "/admin/qoder/authorize":
		result, err = cfg.native.StartLogin(input.Realm, input.VPC)
	case "/admin/qoder/poll":
		var state string
		state, err = cfg.native.PollLogin(r.Context(), input.State)
		result = map[string]string{"status": state}
	case "/admin/qoder/pat":
		err = cfg.native.ImportPAT(r.Context(), input.Realm, input.VPC, input.PAT)
	case "/admin/qoder/account":
		if input.Enabled != nil && !input.Refresh {
			err = cfg.native.SetAccountEnabled(input.ID, *input.Enabled)
		} else if input.Enabled == nil && input.Refresh {
			err = cfg.native.Refresh(r.Context(), input.ID)
		} else {
			err = &qoder.APIError{Status: 400, Detail: "specify one account operation"}
		}
	}
	if err != nil {
		var failure *qoder.APIError
		if errors.As(err, &failure) && failure.Status >= 400 && failure.Status <= 599 {
			jsonReply(w, failure.Status, map[string]string{"error": failure.Detail})
		} else {
			g.log.Warn("Qoder account operation failed", "operation", r.URL.Path)
			jsonReply(w, http.StatusInternalServerError, map[string]string{"error": "Qoder account operation failed"})
		}
		return
	}
	jsonReply(w, http.StatusOK, result)
}
