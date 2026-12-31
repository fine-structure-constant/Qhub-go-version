package gateway

import (
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"maps"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
)

type session struct {
	admin   [sha256.Size]byte
	expires time.Time
}

type adminSessions struct {
	mu     sync.Mutex
	active map[[sha256.Size]byte]session
}

func (s *adminSessions) clear() {
	s.mu.Lock()
	defer s.mu.Unlock()
	clear(s.active)
}

func (s *adminSessions) create(cfg *Config) (string, error) {
	var raw [32]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "", err
	}
	token := hex.EncodeToString(raw[:])
	s.mu.Lock()
	defer s.mu.Unlock()
	now := time.Now()
	if s.active == nil {
		s.active = make(map[[sha256.Size]byte]session)
	}
	maps.DeleteFunc(s.active, func(_ [sha256.Size]byte, item session) bool {
		return !now.Before(item.expires) || item.admin != cfg.adminKey
	})
	if len(s.active) >= 128 {
		var oldest [sha256.Size]byte
		var earliest time.Time
		for k, item := range s.active {
			if earliest.IsZero() || item.expires.Before(earliest) {
				oldest, earliest = k, item.expires
			}
		}
		delete(s.active, oldest)
	}
	s.active[sha256.Sum256([]byte(token))] = session{cfg.adminKey, now.Add(12 * time.Hour)}
	return token, nil
}

func cookieName(cfg *Config) string {
	_, port, _ := net.SplitHostPort(cfg.AdminAddr())
	return "qoder_hub_" + port
}

func setSessionCookie(w http.ResponseWriter, r *http.Request, cfg *Config, token string) {
	path := "/admin/"
	if cfg.SharedPort() {
		path = cfg.AdminPath() + path
	}
	cookie := &http.Cookie{
		Name: cookieName(cfg), Value: token, Path: path, HttpOnly: true,
		Secure:   r.TLS != nil || strings.HasPrefix(r.Header.Get("Origin"), "https://"),
		SameSite: http.SameSiteStrictMode,
	}
	if token == "" {
		cookie.MaxAge = -1
	}
	http.SetCookie(w, cookie)
}

func sameSiteRequest(r *http.Request) bool {
	if site := r.Header.Get("Sec-Fetch-Site"); site != "" && site != "same-origin" && site != "none" {
		return false
	}
	origin := r.Header.Get("Origin")
	if origin == "" {
		return true
	}
	u, err := url.Parse(origin)
	return err == nil && (u.Scheme == "https" || u.Scheme == "http") && strings.EqualFold(u.Host, r.Host)
}

func (s *adminSessions) valid(r *http.Request, cfg *Config) bool {
	// Only same-origin dashboard fetches may use cookies. Never silently
	// substitute a browser session for an explicit, invalid API credential.
	if r.Header.Get("X-Qoder-Dashboard") != "1" || !sameSiteRequest(r) ||
		len(r.Header.Values("Authorization")) != 0 || len(r.Header.Values("X-Api-Key")) != 0 {
		return false
	}
	cookie, err := r.Cookie(cookieName(cfg))
	if err != nil {
		return false
	}
	sum := sha256.Sum256([]byte(cookie.Value))
	s.mu.Lock()
	defer s.mu.Unlock()
	item, ok := s.active[sum]
	return ok && item.admin == cfg.adminKey && time.Now().Before(item.expires)
}

func (g *Gateway) login(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if !sameSiteRequest(r) {
		http.Error(w, "Login requires the dashboard origin", http.StatusForbidden)
		return
	}
	cfg := g.config.Load()
	r.Body = http.MaxBytesReader(w, r.Body, 16<<10)
	err := r.ParseForm()
	sum := sha256.Sum256([]byte(r.PostForm.Get("password")))
	if err != nil || len(r.PostForm["username"]) != 1 || len(r.PostForm["password"]) != 1 ||
		r.PostForm.Get("username") != "admin" || subtle.ConstantTimeCompare(sum[:], cfg.adminKey[:]) != 1 {
		w.Header().Set("Location", "../?login=invalid")
		w.WriteHeader(http.StatusSeeOther)
		return
	}
	token, err := g.sessions.create(cfg)
	if err != nil {
		http.Error(w, "Could not create dashboard session", http.StatusInternalServerError)
		return
	}
	setSessionCookie(w, r, cfg, token)
	// Relative redirect works on both standalone and prefixed dashboards.
	w.Header().Set("Location", "../?login=ok")
	w.WriteHeader(http.StatusSeeOther)
}

func (g *Gateway) logout(w http.ResponseWriter, r *http.Request, cfg *Config) {
	if cookie, err := r.Cookie(cookieName(cfg)); err == nil {
		g.sessions.mu.Lock()
		delete(g.sessions.active, sha256.Sum256([]byte(cookie.Value)))
		g.sessions.mu.Unlock()
	}
	setSessionCookie(w, r, cfg, "")
	jsonReply(w, http.StatusOK, map[string]bool{"ok": true})
}
