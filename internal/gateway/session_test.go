package gateway

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"
)

func TestLANListeners(t *testing.T) {
	_, path, cfg := testGateway(t, "http://127.0.0.1:1")
	for _, pair := range [][2]string{
		{"0.0.0.0:8790", ""},
		{"127.0.0.1:8790", "0.0.0.0:8791"},
		{"0.0.0.0:8790", "127.0.0.1:8791"},
	} {
		cfg.Listen, cfg.AdminListen = pair[0], pair[1]
		writeConfig(t, path, cfg)
		loaded, err := LoadConfig(path)
		if err != nil || loaded.PublicAddr() != pair[0] || loaded.SharedPort() != (pair[1] == "") {
			t.Fatalf("failed to load %v: %v", pair, err)
		}
	}
}

func TestDashboardFormSessions(t *testing.T) {
	g, path, cfg := testGateway(t, "http://127.0.0.1:1")
	const origin = "https://gateway.example"
	for _, separate := range []bool{false, true} {
		cfg.AdminPath = "/my/dashboard"
		prefix := cfg.AdminPath
		if separate {
			cfg.AdminListen = "0.0.0.0:9871"
			prefix = ""
		}
		writeConfig(t, path, cfg)
		loaded, err := LoadConfig(path)
		if err != nil {
			t.Fatal(err)
		}
		g.config.Store(loaded)
		handler := g.Combined()
		if separate {
			handler = g.Admin()
		}
		root := origin + prefix + "/admin/"
		login := func(user, password, from string) *httptest.ResponseRecorder {
			body := url.Values{"username": {user}, "password": {password}}
			r := httptest.NewRequest("POST", root+"login", strings.NewReader(body.Encode()))
			r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
			r.Header.Set("Origin", from)
			w := httptest.NewRecorder()
			handler.ServeHTTP(w, r)
			return w
		}
		assertStatus(t, login("admin", adminKey, "https://elsewhere.example"), 403)
		for _, bad := range []*httptest.ResponseRecorder{login("other", adminKey, origin), login("admin", publicKey, origin)} {
			assertStatus(t, bad, 303)
			if bad.Header().Get("Location") != "../?login=invalid" || bad.Header().Get("Set-Cookie") != "" {
				t.Fatal("invalid credentials set a session")
			}
		}
		ok := login("admin", adminKey, origin)
		assertStatus(t, ok, 303)
		cookies := ok.Result().Cookies()
		if len(cookies) != 1 || !cookies[0].HttpOnly || !cookies[0].Secure || cookies[0].SameSite != http.SameSiteStrictMode ||
			cookies[0].Path != prefix+"/admin/" || strings.Contains(ok.Header().Get("Set-Cookie"), adminKey) {
			t.Fatal("unexpected cookie scope or credential exposure")
		}
		call := func(method, path, from, header string) *httptest.ResponseRecorder {
			r := httptest.NewRequest(method, root+path, nil)
			r.AddCookie(cookies[0])
			r.Header.Set("Origin", from)
			r.Header.Set("X-Qoder-Dashboard", header)
			w := httptest.NewRecorder()
			handler.ServeHTTP(w, r)
			return w
		}
		assertStatus(t, call("GET", "status", origin, "1"), 200)
		assertStatus(t, call("GET", "status", origin, ""), 401)
		assertStatus(t, call("POST", "reload", "https://elsewhere.example", "1"), 401)
		assertStatus(t, call("POST", "logout", origin, "1"), 200)
		assertStatus(t, call("GET", "status", origin, "1"), 401)
		cookies = login("admin", adminKey, origin).Result().Cookies()
		for k, item := range g.sessions.active {
			item.expires = time.Now().Add(-time.Second)
			g.sessions.active[k] = item
		}
		assertStatus(t, call("GET", "status", origin, "1"), 401)
	}
}
