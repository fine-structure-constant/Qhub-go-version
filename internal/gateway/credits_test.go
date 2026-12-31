package gateway

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"
)

func TestLegacyPersonalRetired(t *testing.T) {
	g, path, settings := testGateway(t, "http://127.0.0.1:1")
	old := request(g.Admin(), "POST", "/admin/keys", adminKey, `{"name":"issued","template":"personal"}`)
	assertStatus(t, old, 201)
	var issued struct {
		Secret string
		Key    keyInfo
	}
	if err := json.Unmarshal(old.Body.Bytes(), &issued); err != nil {
		t.Fatal(err)
	}
	settings.Keys[0].SecretEnv = "HUB_PERSONAL_KEY"
	t.Setenv("HUB_PERSONAL_KEY", publicKey)
	writeConfig(t, path, settings)
	assertStatus(t, request(g.Admin(), "POST", "/admin/reload", adminKey, ""), 200)
	current := g.config.Load()
	if len(current.data.Keys) != 0 || identifyKey(current, publicKey) != "" || identifyKey(current, issued.Secret) != issued.Key.ID {
		t.Fatal("legacy credential was kept or issued key lost")
	}
	if !current.decide(RouteQuery{Path: "/v1/models", KeyID: issued.Key.ID}).Allowed {
		t.Fatal("lost legacy permissions")
	}
	assertStatus(t, request(g.Public(), "GET", "/v1/models", publicKey, ""), 401)
	created := request(g.Admin(), "POST", "/admin/keys", adminKey, `{"name":"next"}`)
	assertStatus(t, created, 201)
	if err := json.Unmarshal(created.Body.Bytes(), &issued); err != nil {
		t.Fatal(err)
	}
	if !g.config.Load().decide(RouteQuery{Path: "/v1/models", KeyID: issued.Key.ID}).Allowed {
		t.Fatal("new key not routed")
	}
}

func TestKeyCreditLimitPersistence(t *testing.T) {
	var calls atomic.Int32
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.Header().Set("Content-Type", "text/event-stream")
		io.WriteString(w, "data: "+`{"usage":{"credits":"0.1"}}`+"\n\ndata: [DONE]\n\n")
	}))
	defer s.Close()
	g, path, _ := testGateway(t, s.URL)
	create := request(g.Admin(), "POST", "/admin/keys", adminKey, `{"name":"one","template":"personal","credit_limit":0.3}`)
	assertStatus(t, create, 201)
	var k struct {
		Secret string
		Key    keyInfo
	}
	if err := json.Unmarshal(create.Body.Bytes(), &k); err != nil {
		t.Fatal(err)
	}
	endpoint := "/admin/keys/" + k.Key.ID + "/credits"
	post := func(key string, status int) {
		t.Helper()
		assertStatus(t, request(g.Public(), "POST", "/v1/chat/completions", key, `{"model":"test"}`), status)
	}
	for range 3 {
		post(k.Secret, 200)
	}
	post(k.Secret, 429)
	if calls.Load() != 3 {
		t.Fatal("over-limit request reached upstream")
	}
	fresh, err := LoadConfig(path)
	if err != nil {
		t.Fatal(err)
	}
	g = New(fresh, g.log)
	defer g.CloseIdleConnections()
	post(k.Secret, 429)
	assertStatus(t, request(g.Public(), "GET", "/v1/models", k.Secret, ""), 200)
	assertStatus(t, request(g.Public(), "POST", "/v1/messages/count_tokens", k.Secret, `{}`), 200)
	post(publicKey, 200)
	assertStatus(t, request(g.Admin(), "POST", "/admin/keys/personal/credits", adminKey, `{"credit_limit":0}`), 200)
	post(publicKey, 429)
	assertStatus(t, request(g.Admin(), "POST", endpoint, k.Secret, `{"credit_limit":null}`), 401)
	for _, bad := range []string{`{}`, `{"credit_limit":-1}`, `{"credit_limit":0.0000001}`, `{"credit_limit":2,"other":0}`} {
		assertStatus(t, request(g.Admin(), "POST", endpoint, adminKey, bad), 400)
	}
	post(k.Secret, 429)
	assertStatus(t, request(g.Admin(), "POST", endpoint, adminKey, `{"credit_limit":0.35}`), 200)
	post(k.Secret, 200)
	post(k.Secret, 429)
	assertStatus(t, request(g.Admin(), "POST", endpoint, adminKey, `{"credit_limit":0.1,"reset":true}`), 200)
	post(k.Secret, 200)
	post(k.Secret, 429)
	assertStatus(t, request(g.Admin(), "POST", endpoint, adminKey, `{"credit_limit":null}`), 200)
	post(k.Secret, 200)
	raw, err := os.ReadFile(path + ".credits.local.json")
	if err != nil || strings.Contains(string(raw), k.Secret) || strings.Contains(string(raw), publicKey) {
		t.Fatal("ledger leaked credentials")
	}
}

func TestPendingCreditReservation(t *testing.T) {
	path := t.TempDir() + "/ledger.json"
	b := openCreditBook(path)
	id := "sample"
	limit := 1.0
	if err := b.set(id, &limit, false); err != nil {
		t.Fatal(err)
	}
	if status, _ := b.begin(id); status != 0 {
		t.Fatal(status)
	}
	if status, _ := b.begin(id); status != 429 {
		t.Fatal("parallel call bypassed reservation")
	}
	if err := b.set(id, nil, true); err == nil {
		t.Fatal("reset while in flight")
	}
	if status, _ := openCreditBook(path).begin(id); status != 429 {
		t.Fatal("restart lost reservation")
	}
	if !b.finish(id, requestTrace{Status: 200, Outcome: "http_complete"}) {
		t.Fatal("write failed")
	}
	if status, _ := b.begin(id); status != 429 {
		t.Fatal("missing usage counted as zero")
	}
	if err := b.set(id, &limit, true); err != nil {
		t.Fatal(err)
	}
	if status, _ := b.begin(id); status != 0 {
		t.Fatal(status)
	}
	b.finish(id, requestTrace{Status: 400, Outcome: "gateway_error"})
	if status, _ := b.begin(id); status != 0 {
		t.Fatal("rejected request consumed budget")
	}
	zero := 0.0
	row := requestTrace{Status: 200, Outcome: "http_complete"}
	row.Usage.Credits = &zero
	b.finish(id, row)
	if status, _ := b.begin(id); status != 0 {
		t.Fatal("zero credits treated as missing")
	}
	if err := os.WriteFile(path, []byte("bad"), 0600); err != nil {
		t.Fatal(err)
	}
	if status, _ := openCreditBook(path).begin(id); status != 503 {
		t.Fatal("ignored damaged ledger")
	}
}
