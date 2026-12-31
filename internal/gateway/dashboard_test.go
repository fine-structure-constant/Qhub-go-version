package gateway

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"testing/iotest"
	"time"

	"qoderhub/internal/qoder"
)

func TestManagedKeyLifecycle(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+backendKey {
			t.Error("unexpected upstream authorization")
		}
		w.WriteHeader(200)
	}))
	defer upstream.Close()
	g, path, cfg := testGateway(t, upstream.URL)
	cfg.Keys = append(cfg.Keys, keyConfig{ID: "limited", SecretEnv: "TEST_LIMITED"})
	t.Setenv("TEST_LIMITED", "limited-public-api-key-for-tests")
	cfg.Routes = append(cfg.Routes, routeConfig{ID: "limited", Keys: []string{"limited"}, Model: "Qwen*", Realm: "cn", Endpoints: []string{"/v1/responses"}, Upstreams: []string{"backend-1"}})
	writeConfig(t, path, cfg)
	admin := g.Admin()
	assertStatus(t, request(admin, "POST", "/admin/reload", adminKey, ""), 200)
	original, _ := os.ReadFile(path)
	const body = `{"name":"测试电脑","template":"limited"}`
	for _, payload := range []string{`{}`, `{"name":"a","template":"unknown"}`, `{"name":" ","template":"personal"}`, body + body} {
		assertStatus(t, request(admin, "POST", "/admin/keys", adminKey, payload), 400)
	}
	assertStatus(t, request(admin, "POST", "/admin/keys", publicKey, body), 401)
	assertStatus(t, request(g.Public(), "POST", "/admin/keys", adminKey, body), 404)
	assertStatus(t, request(admin, "DELETE", "/admin/keys/personal", adminKey, ""), 404)
	before := g.config.Load()
	added := request(admin, "POST", "/admin/keys", adminKey, body)
	assertStatus(t, added, 201)
	var issued struct {
		Secret string  `json:"secret"`
		Key    keyInfo `json:"key"`
	}
	if err := json.Unmarshal(added.Body.Bytes(), &issued); err != nil || len(issued.Secret) < 64 || issued.Key.Template != "limited" {
		t.Fatal("invalid key response")
	}
	if identifyKey(before, issued.Secret) != "" || identifyKey(g.config.Load(), issued.Secret) != issued.Key.ID {
		t.Fatal("key update mutated an existing snapshot or failed to publish")
	}
	assertStatus(t, request(admin, "POST", "/admin/keys", adminKey, body), 409)
	assertStatus(t, request(admin, "GET", "/admin/status", issued.Secret, ""), 401)
	assertStatus(t, request(g.Public(), "GET", "/v1/models", issued.Secret, ""), 403)
	assertStatus(t, request(g.Public(), "POST", "/v1/responses", issued.Secret, `{"model":"no"}`), 403)
	assertStatus(t, request(g.Public(), "POST", "/v1/responses?realm=intl", issued.Secret, `{"model":"Qwen"}`), 403)
	assertStatus(t, request(g.Public(), "POST", "/v1/responses", issued.Secret, `{"model":"Qwen"}`), 200)
	sum := sha256.Sum256([]byte(issued.Secret))
	status := request(admin, "GET", "/admin/status", adminKey, "").Body.String()
	file := g.config.Load().keyFile()
	disk, err := os.ReadFile(file)
	if err != nil || strings.Contains(string(disk)+status, issued.Secret) || strings.Contains(status, hex.EncodeToString(sum[:])) || !strings.Contains(status, "测试电脑") {
		t.Fatal("secret handling failure")
	}
	assertStatus(t, request(admin, "POST", "/admin/reload", adminKey, ""), 200)
	if identifyKey(g.config.Load(), issued.Secret) != issued.Key.ID {
		t.Fatal("key lost on reload")
	}
	endpoint := "/admin/keys/" + issued.Key.ID
	assertStatus(t, request(admin, "DELETE", endpoint, issued.Secret, ""), 401)
	if err := os.WriteFile(file, []byte("broken"), 0600); err != nil {
		t.Fatal(err)
	}
	assertStatus(t, request(admin, "DELETE", endpoint, adminKey, ""), 409)
	if identifyKey(g.config.Load(), issued.Secret) == "" {
		t.Fatal("failed save changed active key")
	}
	if err := os.WriteFile(file, disk, 0600); err != nil {
		t.Fatal(err)
	}
	assertStatus(t, request(admin, "DELETE", endpoint, adminKey, ""), 200)
	assertStatus(t, request(g.Public(), "POST", "/v1/responses", issued.Secret, `{"model":"Qwen"}`), 401)
	fresh, err := LoadConfig(path)
	if err != nil || identifyKey(fresh, issued.Secret) != "" || identifyKey(fresh, publicKey) != "personal" {
		t.Fatal("revocation did not persist")
	}
	content, _ := os.ReadFile(path)
	if string(content) != string(original) {
		t.Fatal("original config changed")
	}
}

func TestUsagePassthrough(t *testing.T) {
	tests := []struct{ kind, body string }{
		{"application/json", `{"usage":{"prompt_tokens":12,"completion_tokens":3,"credit":0}}`},
		{"text/event-stream; charset=utf-8", "data: {\"message\":{\"usage\":{\"input_tokens\":12}}}\r\n\r\ndata: {\"usage\":{\"output_tokens\":2}}\n\ndata: {\"usage\":{\"output_tokens\":3,\"credits\":0}}\n\n"},
		{"text/event-stream", "data: {\"response\":{\"usage\":{\"input_tokens\":12,\"output_tokens\":3,\"credits\":0}}}\n\n"},
	}
	for _, test := range tests {
		resp := &http.Response{Header: http.Header{"Content-Type": {test.kind}}, Body: io.NopCloser(iotest.OneByteReader(strings.NewReader(test.body)))}
		var meter qoder.Meter
		observeUsage(resp, &meter)
		out, err := io.ReadAll(resp.Body)
		resp.Body.Close()
		u := meter.Snapshot()
		if err != nil || string(out) != test.body || u.Input == nil || *u.Input != 12 || u.Output == nil || *u.Output != 3 || u.Credits == nil || *u.Credits != 0 {
			t.Errorf("usage capture or pass-through failed for %s", test.kind)
		}
	}
}

func TestActivityRollup(t *testing.T) {
	var a activity
	var m qoder.Meter
	m.Observe(map[string]any{"prompt_tokens": 3.0, "credits": 0.25})
	u := m.Snapshot()
	u.Model = "auto"
	u.Account = "alice"
	for i := 0; i < 125; i++ {
		a.add(requestTrace{ID: uint64(i), ActualRealm: "cn", KeyID: "personal", Usage: u, Status: 200, Outcome: "http_complete"})
	}
	stats, rows := a.snapshot()
	if len(rows) != 100 || rows[0].ID != 124 || stats.Requests != 125 || stats.Input != 375 || stats.Outputs != 0 ||
		stats.ByKey["personal"].Credits != 31.25 || stats.ByModel["cn/auto"].Charges != 125 || stats.ByAccount["alice"].Requests != 125 {
		t.Fatal("running counters were limited to recent requests or counted missing fields")
	}
	var s usageStats
	s.add(rows[0], time.Unix(60, 0))
	s.add(rows[0], time.Unix(61*60, 0))
	if s.Minutes[1].Requests != 1 || s.Minutes[1].Minute != 61 {
		t.Fatal("previous hour retained")
	}
}

func TestCachedUsageRollup(t *testing.T) {
	var usage usageStats
	var meter qoder.Meter
	// Multiple cumulative frames and two names for the same cached prefix.
	frame := map[string]any{"prompt_tokens": 211083.0, "prompt_cache_hit_tokens": 210944.0, "cached_tokens": 210944.0}
	meter.Observe(frame)
	meter.Observe(frame)
	meter.Observe(map[string]any{"completion_tokens": 203.0, "reasoning_tokens": 45.0, "credits": 0.25})
	row := requestTrace{ActualRealm: "cn", KeyID: "client", Usage: meter.Snapshot(), Status: 200, Outcome: "http_complete"}
	row.Usage.Model, row.Usage.Account = "DeepSeek-Flash", "example"
	usage.add(row, time.Unix(60, 0))
	for _, c := range []counters{usage.counters, usage.ByKey["client"], usage.ByAccount["example"], usage.ByModel["cn/DeepSeek-Flash"], usage.Minutes[1].counters} {
		if c.Input != 211083 || c.Output != 203 || c.CacheReads != 210944 || c.Uncached != 139 ||
			c.Reasoning != 45 || c.Credits != 0.25 || c.CacheReports != 1 || c.ReasoningReports != 1 {
			t.Fatal(c)
		}
	}
	var unknown qoder.Meter
	unknown.Observe(map[string]any{"prompt_tokens": 5.0})
	usage.add(requestTrace{Usage: unknown.Snapshot()}, time.Unix(60, 0))
	if usage.Input != 211088 || usage.Inputs != 2 || usage.CacheReports != 1 || usage.Uncached != 139 {
		t.Fatal("treated unreported cache use as a miss")
	}
}
