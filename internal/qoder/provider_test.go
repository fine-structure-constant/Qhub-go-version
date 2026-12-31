package qoder

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func mockProvider(t *testing.T, dir string, handler http.HandlerFunc) *Provider {
	t.Helper()
	p, err := New(Settings{AccountsDir: dir})
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)
	t.Cleanup(p.CloseIdleConnections)
	ep := p.regions["cn"]
	ep.website, ep.accounts, ep.gateway = server.URL, server.URL, server.URL
	p.regions["cn"] = ep
	return p
}

func writeFixture(t *testing.T, dir, name, body string) {
	t.Helper()
	filename := filepath.Join(dir, name)
	if err := os.MkdirAll(filepath.Dir(filename), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filename, []byte(body), 0600); err != nil {
		t.Fatal(err)
	}
}

func TestNativeInferenceRefreshAndProtocols(t *testing.T) {
	dir := t.TempDir()
	writeFixture(t, dir, "old.json", `{"uid":"old","realm":"cn","domain":"qoder.com.cn","group":"dev","enabled":true,"accessToken":"jt-old","refreshToken":"jrt-old","expiresAt":10000000,"keepThis":[1,2]}`)
	var refreshed atomic.Int64
	p := mockProvider(t, dir, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/qsvr/api/v3/model/list":
			_, _ = io.WriteString(w, `{"qcode":[]}`)
		case "/api/v1/jobToken/refresh":
			var body map[string]string
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil || body["refresh_token"] != "jrt-old" {
				t.Error("refresh did not use the imported token")
			}
			refreshed.Add(1)
			_, _ = io.WriteString(w, `{"token":"jt-new","refresh_token":"jrt-next","expires_in":86400000}`)
		case "/algo/api/v2/service/pro/sse/agent_chat_generation":
			if r.Header.Get("X-Model-Key") != "qfmodel" || !strings.HasPrefix(r.Header.Get("Authorization"), "Bearer COSY.") || r.Header.Get("Cosy-User") != "old" {
				t.Errorf("missing Qoder model and account authentication headers")
			}
			if r.URL.Query().Get("Encode") != "1" {
				t.Error("invalid chat query")
			}
			wire, _ := io.ReadAll(r.Body)
			n := len(wire) / 3
			plain, err := qoderEncoding.DecodeString(string(wire[len(wire)-n:]) + string(wire[n:len(wire)-n]) + string(wire[:n]))
			var decoded object
			if err != nil || json.Unmarshal(plain, &decoded) != nil || decoded["stream"] != true ||
				len(objects(decoded["messages"])) == 0 || decoded["model_config"].(map[string]any)["key"] != "qfmodel" {
				t.Error("chat input was not converted to the Qoder request schema")
			}
			w.Header().Set("Content-Type", "text/event-stream")
			for _, chunk := range []string{
				`{"choices":[{"delta":{"role":"assistant","content":"你好"}}]}`,
				`{"choices":[{"delta":{"tool_calls":[{"index":0,"id":"call_ping","function":{"name":"ping","arguments":"{\"value\":"}}]}}]}`,
				`{"choices":[{"delta":{"tool_calls":[{"index":0,"function":{"arguments":"1}"}}]},"finish_reason":"tool_calls"}],"usage":{"prompt_tokens":5,"completion_tokens":3,"credits":0.25}}`,
				"[DONE]",
			} {
				data, _ := json.Marshal(object{"statusCodeValue": 200, "body": chunk})
				_, _ = io.WriteString(w, "data: "+string(data)+"\n\n")
			}
		default:
			t.Errorf("unexpected upstream call %s", r.URL)
			w.WriteHeader(404)
		}
	})
	ctx := context.Background()
	tests := []struct{ path, body, contains string }{
		{"/v1/chat/completions", `{"model":"Qwen3.8-Flash","messages":[{"role":"user","content":"go"}]}`, `"finish_reason":"tool_calls"`},
		{"/v1/responses", `{"model":"Qwen3.8-Flash","input":"go","stream":true}`, "event: response.completed"},
		{"/v1/messages", `{"model":"Qwen3.8-Flash","messages":[{"role":"user","content":"go"}],"stream":true}`, "event: message_stop"},
	}
	for _, test := range tests {
		var meter Meter
		reply, err := p.Call(ctx, Input{Path: test.path, Tenant: "personal", Body: []byte(test.body), Meter: &meter})
		if err != nil {
			t.Fatalf("%s: %v", test.path, err)
		}
		raw, err := io.ReadAll(reply.Body)
		reply.Body.Close()
		report := meter.Snapshot()
		if report.Model != "Qwen3.8-Flash" || report.Account != "old" || report.Credits == nil || *report.Credits != 0.25 ||
			report.Input == nil || *report.Input != 5 || report.Output == nil || *report.Output != 3 {
			t.Errorf("missing native usage for %s", test.path)
		}
		if err != nil || !strings.Contains(string(raw), test.contains) || !strings.Contains(string(raw), "ping") || !strings.Contains(string(raw), "你好") {
			t.Fatalf("%s: incomplete response %s (%v)", test.path, raw, err)
		}
	}
	if refreshed.Load() != 1 {
		t.Fatalf("refreshed %d times, want one", refreshed.Load())
	}
	raw, err := os.ReadFile(filepath.Join(dir, "old.json"))
	var updated object
	if err != nil || json.Unmarshal(raw, &updated) != nil || updated["accessToken"] != "jt-new" ||
		updated["refreshToken"] != "jrt-next" || updated["keepThis"] == nil || updated["group"] != "dev" {
		t.Fatal("legacy account refresh lost persisted fields")
	}
}

func TestDeviceLoginAndPAT(t *testing.T) {
	dir := t.TempDir()
	var browserChallenge atomic.Value
	p := mockProvider(t, dir, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v1/deviceToken/poll":
			sum := sha256.Sum256([]byte(r.URL.Query().Get("verifier")))
			if base64.RawURLEncoding.EncodeToString(sum[:]) != browserChallenge.Load() {
				t.Error("browser challenge did not match poll verifier")
			}
			_, _ = io.WriteString(w, `{"token":"dt-device","refresh_token":"drt-device","user_id":789,"expires_in":1000000}`)
		case "/api/v1/jobToken/exchange":
			var body map[string]string
			if json.NewDecoder(r.Body).Decode(&body) != nil || body["personal_token"] != "pt-test" {
				t.Error("missing supplied PAT")
			}
			_, _ = io.WriteString(w, `{"token":"jt-pat","refresh_token":"jrt-pat"}`)
		case "/api/v1/userinfo":
			if r.Header.Get("Authorization") == "Bearer jt-pat" {
				_, _ = io.WriteString(w, `{"id":456,"name":"PAT account"}`)
			} else {
				_, _ = io.WriteString(w, `{"id":789,"name":"Browser account"}`)
			}
		default:
			w.WriteHeader(404)
		}
	})
	grant, err := p.StartLogin("cn", "")
	if err != nil {
		t.Fatal(err)
	}
	authorization, err := http.NewRequest(http.MethodGet, grant.URL, nil)
	if err != nil || authorization.URL.Path != "/device/selectAccounts" || authorization.URL.Query().Get("machine_id") == "" {
		t.Fatal("invalid device grant URL")
	}
	browserChallenge.Store(authorization.URL.Query().Get("challenge"))
	if status, err := p.PollLogin(context.Background(), grant.State); err != nil || status != "authorized" {
		t.Fatalf("poll: %s, %v", status, err)
	}
	if err := p.ImportPAT(context.Background(), "cn", "", "pt-test"); err != nil {
		t.Fatal(err)
	}
	if err := p.SetAccountEnabled("456", false); err != nil {
		t.Fatal(err)
	}
	reopened, err := openAccounts(dir)
	if err != nil {
		t.Fatal(err)
	}
	legacy, _ := reopened.get("789")
	imported, _ := reopened.get("456")
	if legacy.AccessToken != "dt-device" || legacy.Expires.Before(time.Now()) ||
		imported.Enabled || imported.PAT != "pt-test" || imported.Source != "pat" {
		t.Fatal("Qoder authorizations did not survive reload")
	}
}

func TestAccountScheduleKeepsTiersAndKeyScope(t *testing.T) {
	dir := t.TempDir()
	writeFixture(t, dir, "cn.json", `{"uid":"cn","realm":"cn","accessToken":"jt-cn","group":"work"}`)
	writeFixture(t, dir, "intl.json", `{"uid":"intl","realm":"intl","accessToken":"jt-intl","group":"other"}`)
	writeFixture(t, dir, "admin/routing.json", `{
		"board_enabled":true, "tiers":[{"id":"first","accounts":["cn"]},{"id":"fallback","accounts":["intl"]}],
		"rules":[{"model":"*","key_ids":["personal"],"groups":["work"]}],
		"policy":{"strategy":"weighted-round-robin"}
	}`)
	p, err := New(Settings{AccountsDir: dir})
	if err != nil {
		t.Fatal(err)
	}
	first, ok := p.choose(Input{Tenant: "personal"}, "auto", "example", nil)
	if !ok || first.UID != "cn" {
		t.Fatal("first tier not selected")
	}
	if _, found := p.choose(Input{Tenant: "personal"}, "auto", "example", map[string]bool{"cn": true}); found {
		t.Fatal("account fallback bypassed key scope")
	}
	if _, found := p.choose(Input{Tenant: "issued", PolicyKey: "personal"}, "auto", "example", map[string]bool{"cn": true}); found {
		t.Fatal("managed key bypassed the template account scope")
	}
	backup, ok := p.choose(Input{Tenant: "another"}, "auto", "", map[string]bool{"cn": true})
	if !ok || backup.UID != "intl" {
		t.Fatal("unrestricted request did not use fallback account")
	}
}

func TestAdminCatalogAndAccountSnapshot(t *testing.T) {
	dir := t.TempDir()
	writeFixture(t, dir, "demo.json", `{"uid":"demo","credits":{"remain":42,"remain_effective":0,"updated_at":1800000000,"other":"private"}}`)
	p, err := New(Settings{AccountsDir: dir})
	if err != nil {
		t.Fatal(err)
	}
	defer p.CloseIdleConnections()
	a := p.Accounts()[0]
	if a.Balance == nil || *a.Balance != 0 || a.BalanceAt == nil || a.BalanceAt.Unix() != 1800000000 {
		t.Fatal("snapshot lost zero or timestamp")
	}
	for _, m := range p.Catalog(context.Background(), "intl") {
		if m.ID == "auto" {
			t.Fatal("disabled entry exposed")
		}
	}
	for _, m := range p.Catalog(context.Background(), "cn") {
		if m.Key == "qfmodel" && m.PriceFactor != nil && *m.PriceFactor == 0 {
			return
		}
	}
	t.Fatal("zero multiplier not retained")
}
