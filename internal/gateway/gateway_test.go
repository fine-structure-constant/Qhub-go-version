package gateway

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

const (
	publicKey  = "public-test-key-000000001"
	adminKey   = "admin-test-key-0000000001"
	backendKey = "backend-test-key-00000001"
)

func testGateway(t *testing.T, origins ...string) (*Gateway, string, fileConfig) {
	t.Helper()
	t.Setenv("TEST_PUBLIC_KEY", publicKey)
	t.Setenv("TEST_ADMIN_KEY", adminKey)
	t.Setenv("TEST_BACKEND_KEY", backendKey)
	data := fileConfig{
		AdminKeyEnv: "TEST_ADMIN_KEY",
		Keys:        []keyConfig{{ID: "personal", SecretEnv: "TEST_PUBLIC_KEY"}},
		Routes:      []routeConfig{{ID: "default", Model: "*", Keys: []string{"personal"}}},
	}
	for _, origin := range origins {
		id := "backend-" + traceID(uint64(len(data.Upstreams)+1))
		data.Upstreams = append(data.Upstreams, upstreamConfig{ID: id, URL: origin, SecretEnv: "TEST_BACKEND_KEY"})
		data.Routes[0].Upstreams = append(data.Routes[0].Upstreams, id)
	}
	filename := filepath.Join(t.TempDir(), "hub.json")
	writeConfig(t, filename, data)
	cfg, err := LoadConfig(filename)
	if err != nil {
		t.Fatal(err)
	}
	g := New(cfg, slog.New(slog.NewTextHandler(io.Discard, nil)))
	t.Cleanup(g.CloseIdleConnections)
	return g, filename, data
}

func writeConfig(t *testing.T, filename string, config fileConfig) {
	t.Helper()
	raw, err := json.Marshal(config)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filename, raw, 0600); err != nil {
		t.Fatal(err)
	}
}

func request(handler http.Handler, method, path, key, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	if key != "" {
		req.Header.Set("Authorization", "Bearer "+key)
	}
	out := httptest.NewRecorder()
	handler.ServeHTTP(out, req)
	return out
}

func assertStatus(t *testing.T, response *httptest.ResponseRecorder, want int) {
	t.Helper()
	if response.Code != want {
		t.Fatalf("status = %d, want %d, body %s", response.Code, want, response.Body)
	}
}

func TestAPIAndAdminAreIsolated(t *testing.T) {
	var received atomic.Int64
	body := `{"model":"Qwen/test","input":[{"role":"user","content":"你好"}],"stream":false}`
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		received.Add(1)
		if r.Header.Get("Authorization") != "Bearer "+backendKey || r.Header.Get("X-Api-Key") != "" ||
			r.Header.Get("CF-Access-Jwt-Assertion") != "" || r.Header.Get("Cookie") != "" {
			t.Error("incorrect authentication header forwarding")
		}
		if r.Header.Get("X-Realm") != "cn" || r.Header.Get("X-Session-Id") != "sample-session" {
			t.Error("request scope or session header missing")
		}
		if r.URL.Path != "/v1/responses" || r.URL.RawQuery != "" {
			t.Errorf("forwarded URL = %s", r.URL)
		}
		if raw, _ := io.ReadAll(r.Body); string(raw) != body {
			t.Errorf("protocol changed: %s", raw)
		}
		w.Header().Set("X-Qoder-Realm", "cn")
		w.Header().Set("Set-Cookie", "private=example")
		w.Header().Set("Connection", "X-Private-Hop")
		w.Header().Set("X-Private-Hop", "example")
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"id":"response-test"}`)
	}))
	defer upstream.Close()
	g, _, _ := testGateway(t, upstream.URL)

	for _, name := range []string{"/", "/admin/status", "/settings", "/accounts", "/v1/models/refresh", "/health"} {
		assertStatus(t, request(g.Public(), http.MethodGet, name, publicKey, ""), 404)
	}
	assertStatus(t, request(g.Public(), http.MethodGet, "/livez", "", ""), 200)
	assertStatus(t, request(g.Public(), http.MethodPost, "/v1/responses", adminKey, body), 401)
	assertStatus(t, request(g.Admin(), http.MethodGet, "/admin/status", publicKey, ""), 401)
	assertStatus(t, request(g.Admin(), http.MethodGet, "/v1/models", adminKey, ""), 404)
	assertStatus(t, request(g.Public(), http.MethodPost, "/v1/responses", publicKey, "null"), 400)
	if received.Load() != 0 {
		t.Fatal("an unauthorized or invalid request reached the upstream")
	}
	req := httptest.NewRequest(http.MethodPost, "/responses?realm=cn", strings.NewReader(body))
	req.Header.Set("X-Api-Key", publicKey)
	req.Header.Set("X-Session-Id", "sample-session")
	req.Header.Set("CF-Access-Jwt-Assertion", "private")
	req.Header.Set("Cookie", "private=example")
	out := httptest.NewRecorder()
	g.Public().ServeHTTP(out, req)
	assertStatus(t, out, 200)
	if out.Body.String() != `{"id":"response-test"}` || out.Header().Get("X-Qoder-Realm") != "cn" ||
		out.Header().Get("Set-Cookie") != "" || out.Header().Get("X-Private-Hop") != "" ||
		out.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("response contents or headers changed: %v, %s", out.Header(), out.Body)
	}
	status := request(g.Admin(), http.MethodGet, "/admin/status", adminKey, "")
	assertStatus(t, status, 200)
	if !strings.Contains(status.Body.String(), `"actual_realm":"cn"`) {
		t.Fatalf("runtime trace missing route result: %s", status.Body)
	}
	for _, value := range []string{publicKey, adminKey, backendKey, "你好"} {
		if strings.Contains(status.Body.String(), value) {
			t.Fatal("admin status contains request data or credentials")
		}
	}
}

func TestRoutePreviewAndAtomicReload(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, r.Header.Get("X-Realm"))
	}))
	defer upstream.Close()
	g, filename, data := testGateway(t, upstream.URL)
	const body = `{"model":"Qwen-A","messages":[]}`
	const preview = `{"key_id":"personal","path":"/v1/chat/completions","model":"Qwen-A"}`

	data.Routes = []routeConfig{{
		ID: "domestic", Model: "Qwen-*", Realm: "cn",
		Keys: []string{"personal"}, Upstreams: []string{"backend-1"},
	}}
	writeConfig(t, filename, data)
	assertStatus(t, request(g.Admin(), http.MethodPost, "/admin/reload", adminKey, ""), 200)
	out := request(g.Admin(), http.MethodPost, "/admin/preview", adminKey, preview)
	assertStatus(t, out, 200)
	var decision Decision
	if err := json.Unmarshal(out.Body.Bytes(), &decision); err != nil || !decision.Allowed || decision.Realm != "cn" || decision.Rule != "domestic" {
		t.Fatalf("unexpected route preview: %s", out.Body)
	}
	out = request(g.Public(), http.MethodPost, "/v1/chat/completions", publicKey, body)
	assertStatus(t, out, 200)
	if out.Body.String() != decision.Realm {
		t.Fatal("route preview differs from request")
	}
	assertStatus(t, request(g.Public(), http.MethodPost, "/v1/chat/completions?realm=intl", publicKey, body), 403)
	assertStatus(t, request(g.Public(), http.MethodPost, "/v1/chat/completions", publicKey, `{"MODEL":"Qwen-A"}`), 403)
	data.Routes[0].Upstreams = []string{"invalid"}
	writeConfig(t, filename, data)
	assertStatus(t, request(g.Admin(), http.MethodPost, "/admin/reload", adminKey, ""), 400)
	if g.config.Load().revision != decision.Revision {
		t.Fatal("invalid reload replaced the active config")
	}
}

func TestStreamingFlushAndClientCancellation(t *testing.T) {
	canceled := make(chan struct{})
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		defer close(canceled)
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, "event: message_start\ndata: {}\n\n")
		w.(http.Flusher).Flush()
		select {
		case <-req.Context().Done():
		case <-time.After(6 * time.Second):
			t.Error("upstream remained connected after client closure")
		}
	}))
	defer upstream.Close()
	g, filename, cfg := testGateway(t, upstream.URL)
	cfg.MaxInflight = 1
	writeConfig(t, filename, cfg)
	assertStatus(t, request(g.Admin(), http.MethodPost, "/admin/reload", adminKey, ""), 200)
	server := httptest.NewServer(g.Public())
	defer server.Close()
	client := &http.Client{Timeout: 3 * time.Second}
	req, err := http.NewRequest(http.MethodPost, server.URL+"/v1/messages", bytes.NewBufferString(`{"model":"test","stream":true}`))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("X-Api-Key", publicKey)
	resp, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	first, err := bufio.NewReader(resp.Body).ReadString('\n')
	if err != nil || first != "event: message_start\n" {
		t.Fatalf("first SSE frame not flushed before upstream completed: %q %v", first, err)
	}
	assertStatus(t, request(g.Public(), http.MethodPost, "/v1/messages", publicKey, `{"model":"test"}`), 429)
	_ = resp.Body.Close()
	select {
	case <-canceled:
	case <-time.After(2 * time.Second):
		t.Fatal("cancel did not propagate upstream")
	}
}

func TestFailoverOnlyBeforeConnection(t *testing.T) {
	var calls atomic.Int64
	backup := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls.Add(1)
		_, _ = io.WriteString(w, "backup")
	}))
	defer backup.Close()
	primary := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusServiceUnavailable)
		_, _ = io.WriteString(w, "primary unavailable")
	}))
	defer primary.Close()
	const body = `{"model":"test"}`

	g, filename, cfg := testGateway(t, "http://127.0.0.1:1", backup.URL)
	transport := g.client.Transport.(*http.Transport)
	dial := transport.DialContext
	transport.DialContext = func(ctx context.Context, network, address string) (net.Conn, error) {
		if address == "127.0.0.1:1" {
			return nil, errors.New("simulated connection refusal")
		}
		return dial(ctx, network, address)
	}
	out := request(g.Public(), http.MethodPost, "/v1/chat/completions", publicKey, body)
	assertStatus(t, out, 200)
	if out.Body.String() != "backup" || calls.Load() != 1 {
		t.Fatal("connect-only failover did not use backup")
	}
	cfg.Upstreams[0].URL = primary.URL
	writeConfig(t, filename, cfg)
	assertStatus(t, request(g.Admin(), http.MethodPost, "/admin/reload", adminKey, ""), 200)
	out = request(g.Public(), http.MethodPost, "/v1/chat/completions", publicKey, body)
	assertStatus(t, out, 503)
	if out.Body.String() != "primary unavailable" || calls.Load() != 1 {
		t.Fatal("upstream HTTP error was retried")
	}
}

func TestValidationAndBodyLimit(t *testing.T) {
	g, filename, cfg := testGateway(t, "http://127.0.0.1:1")
	cfg.MaxBodyMiB = 1
	writeConfig(t, filename, cfg)
	assertStatus(t, request(g.Admin(), http.MethodPost, "/admin/reload", adminKey, ""), 200)
	body := strings.Repeat(" ", 1<<20) + "{}"
	req := httptest.NewRequest(http.MethodPost, "/v1/messages", strings.NewReader(body))
	req.ContentLength = -1
	req.Header.Set("X-Api-Key", publicKey)
	out := httptest.NewRecorder()
	g.Public().ServeHTTP(out, req)
	assertStatus(t, out, 413)
	if !strings.Contains(out.Body.String(), `"type":"error"`) {
		t.Fatal("Anthropic endpoint did not get an Anthropic error envelope")
	}
	for _, address := range []string{"0.0.0.0:0", "0.0.0.0:8790", "192.0.2.1:8792", "127.0.0.1:http", "127.0.0.1:65536"} {
		cfg.AdminListen = address
		writeConfig(t, filename, cfg)
		if _, err := LoadConfig(filename); err == nil {
			t.Errorf("accepted invalid admin listener %q", address)
		}
	}
	cfg.AdminListen = ""
	cfg.Upstreams[0].URL = "http://example.org"
	writeConfig(t, filename, cfg)
	if _, err := LoadConfig(filename); err == nil {
		t.Fatal("allowed plaintext upstream outside loopback")
	}
}

func TestPortableConfigAndSharedListener(t *testing.T) {
	dir := t.TempDir()
	filename := filepath.Join(dir, "custom.json")
	if err := InitConfig(filename); err != nil {
		t.Fatal(err)
	}
	if err := InitConfig(filename); err == nil {
		t.Fatal("second initialization replaced existing data")
	}
	raw, err := os.ReadFile(filepath.Join(dir, "hub-secrets.json"))
	if err != nil {
		t.Fatal(err)
	}
	var keys map[string]string
	if err := json.Unmarshal(raw, &keys); err != nil {
		t.Fatal(err)
	}
	cfg, err := LoadConfig(filename)
	if err != nil {
		t.Fatal(err)
	}
	if !cfg.SharedPort() || cfg.AdminPath() != "/dashboard" || cfg.native == nil ||
		cfg.data.Qoder.AccountsDir != filepath.Join(dir, "accounts") {
		t.Fatal("portable defaults did not use the config directory and one listener")
	}
	g := New(cfg, slog.New(slog.NewTextHandler(io.Discard, nil)))
	defer g.CloseIdleConnections()
	handler := g.Combined()
	assertStatus(t, request(handler, http.MethodGet, "/dashboard/", "", ""), 200)
	assertStatus(t, request(handler, http.MethodGet, "/dashboard/app.js", "", ""), 200)
	if len(keys) != 1 || keys["HUB_ADMIN_KEY"] == "" || len(cfg.keys) != 0 {
		t.Fatal("unexpected bootstrap inference key")
	}
	assertStatus(t, request(handler, http.MethodGet, "/v1/models", keys["HUB_ADMIN_KEY"], ""), 401)
	assertStatus(t, request(handler, http.MethodGet, "/dashboard/admin/qoder/accounts", keys["HUB_ADMIN_KEY"], ""), 200)
	assertStatus(t, request(handler, http.MethodGet, "/admin/status", keys["HUB_ADMIN_KEY"], ""), 404)
	created := request(handler, http.MethodPost, "/dashboard/admin/keys", keys["HUB_ADMIN_KEY"], `{"name":"laptop"}`)
	assertStatus(t, created, 201)
	var api struct{ Secret string }
	if err := json.Unmarshal(created.Body.Bytes(), &api); err != nil {
		t.Fatal(err)
	}
	models := request(handler, http.MethodGet, "/v1/models", api.Secret, "")
	assertStatus(t, models, 200)
	if !strings.Contains(models.Body.String(), "Qwen3.8-Flash") {
		t.Fatal("native provider did not load its embedded model catalog")
	}
}
