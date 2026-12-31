package gateway

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptrace"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"qoderhub/internal/qoder"
)

type Gateway struct {
	config   atomic.Pointer[Config]
	reload   sync.Mutex
	inflight atomic.Int64
	sequence atomic.Uint64
	started  time.Time
	client   *http.Client
	activity activity
	credits  *creditBook
	sessions adminSessions
	log      *slog.Logger
}

func New(cfg *Config, logger *slog.Logger) *Gateway {
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.Proxy = nil
	transport.DialContext = (&net.Dialer{Timeout: 5 * time.Second, KeepAlive: 30 * time.Second}).DialContext
	transport.DisableCompression = true
	transport.MaxIdleConnsPerHost = 16
	g := &Gateway{
		started: time.Now(),
		credits: openCreditBook(cfg.path + ".credits.local.json"),
		client: &http.Client{Transport: transport, CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		}},
		log: logger,
	}
	g.config.Store(cfg)
	return g
}

func (g *Gateway) CloseIdleConnections() {
	g.client.CloseIdleConnections()
	if provider := g.config.Load().native; provider != nil {
		provider.CloseIdleConnections()
	}
}

func (g *Gateway) Run(ctx context.Context) {
	if provider := g.config.Load().native; provider != nil {
		provider.Run(ctx)
	}
}

func (g *Gateway) Public() http.Handler {
	return http.HandlerFunc(g.servePublic)
}

func (g *Gateway) servePublic(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if r.URL.Path == "/livez" && r.Method == http.MethodGet {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		_, _ = io.WriteString(w, "ok\n")
		return
	}
	ep, ok := apiEndpoint(r.URL.Path)
	if !ok || r.URL.RawPath != "" {
		apiError(w, ep, http.StatusNotFound, "API endpoint not found")
		return
	}
	if r.Method != ep.method {
		w.Header().Set("Allow", ep.method)
		apiError(w, ep, http.StatusMethodNotAllowed, "method not allowed")
		return
	}

	cfg := g.config.Load()
	keyID := identifyKey(cfg, suppliedKey(r.Header))
	if keyID == "" {
		apiError(w, ep, http.StatusUnauthorized, "invalid gateway API key")
		return
	}
	if !g.acquire(cfg.data.MaxInflight) {
		w.Header().Set("Retry-After", "1")
		apiError(w, ep, http.StatusTooManyRequests, "gateway concurrency limit reached")
		return
	}
	defer g.inflight.Add(-1)

	start := time.Now()
	t := requestTrace{
		ID: g.sequence.Add(1), Time: start.UTC(), Path: ep.path, KeyID: keyID, Revision: cfg.revision,
	}
	w.Header().Set("X-Gateway-Request-ID", traceID(t.ID))
	var meter qoder.Meter
	var metered bool
	defer func() {
		t.Usage = meter.Snapshot()
		if t.Outcome == "http_complete" && t.Usage.StreamError != 0 {
			t.Outcome = "stream_error"
		}
		if metered && !g.credits.finish(keyID, t) {
			g.log.Error("credit ledger write failed", "id", t.ID)
		}
		t.ElapsedMS = time.Since(start).Milliseconds()
		g.activity.add(t)
		g.log.Info("request", "id", t.ID, "path", t.Path, "key", t.KeyID, "model", t.Model,
			"route", t.Route, "upstream", t.Upstream, "realm", t.ActualRealm, "status", t.Status,
			"outcome", t.Outcome, "stream_error", t.Usage.StreamError, "ms", t.ElapsedMS, "attempts", t.Attempts)
	}()

	query, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil {
		fail(w, ep, &t, http.StatusBadRequest, "invalid query string")
		return
	}
	realm, err := requestedRealm(r.Header.Values("X-Realm"), query["realm"])
	if err != nil {
		fail(w, ep, &t, http.StatusBadRequest, "invalid or conflicting realm")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), cfg.timeout)
	defer cancel()
	raw, model, code := readRequest(w, r, cfg)
	if code != 0 {
		fail(w, ep, &t, code, requestError(code))
		return
	}
	model = effectiveModel(ep, model)
	t.Model = model
	decision := cfg.decide(RouteQuery{KeyID: keyID, Path: ep.path, Model: model, Realm: realm})
	t.Route, t.Realm, t.Reason = decision.Rule, decision.Realm, decision.Reason
	if !decision.Allowed {
		fail(w, ep, &t, http.StatusForbidden, decision.Reason)
		return
	}
	if ep.method == http.MethodPost && ep.path != "/v1/messages/count_tokens" {
		if status, message := g.credits.begin(keyID); status != 0 {
			fail(w, ep, &t, status, message)
			return
		}
		metered = true
	}
	resp, err := g.open(ctx, cfg, decision, r.Header, ep, forwardedQuery(query, ep, decision.Realm), raw, &t, &meter)
	if err != nil {
		if r.Context().Err() != nil {
			t.Status, t.Outcome = 499, "client_closed"
			return
		}
		var qoderError *qoder.APIError
		if errors.As(err, &qoderError) && qoderError.Status >= 400 && qoderError.Status <= 599 {
			fail(w, ep, &t, qoderError.Status, qoderError.Detail)
		} else if errors.Is(err, context.DeadlineExceeded) {
			fail(w, ep, &t, http.StatusGatewayTimeout, "upstream deadline exceeded")
		} else {
			fail(w, ep, &t, http.StatusBadGateway, "could not reach the configured upstream")
		}
		return
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 && resp.StatusCode < 400 {
		fail(w, ep, &t, http.StatusBadGateway, "unexpected redirect from upstream")
		return
	}
	t.Status = resp.StatusCode
	if value := resp.Header.Get("X-Qoder-Realm"); validRealm(value) {
		t.ActualRealm = value
	}
	headerMS := time.Since(start).Milliseconds()
	t.HeaderMS = &headerMS
	t.Outcome = "http_complete"
	if !cfg.backends[t.Upstream].native && t.Status < 300 && ep.method == http.MethodPost && ep.path != "/v1/messages/count_tokens" {
		observeUsage(resp, &meter)
	}
	if err := relay(w, resp); err != nil {
		t.Outcome = "response_interrupted"
		if r.Context().Err() != nil {
			t.Outcome = "client_closed"
		}
		// The protocol has already started. Abort the HTTP stream instead of
		// closing it with a terminal chunk that suggests a complete response.
		panic(http.ErrAbortHandler)
	}
}

func (g *Gateway) acquire(limit int) bool {
	for {
		active := g.inflight.Load()
		if active >= int64(limit) {
			return false
		}
		if g.inflight.CompareAndSwap(active, active+1) {
			return true
		}
	}
}

func requestedRealm(header, query []string) (string, error) {
	if len(header) > 1 || len(query) > 1 {
		return "", errors.New("more than one realm value")
	}
	realm := ""
	for _, values := range [][]string{header, query} {
		if len(values) == 0 {
			continue
		}
		value := strings.ToLower(strings.TrimSpace(values[0]))
		if !validRealm(value) || (realm != "" && value != "" && value != realm) {
			return "", errors.New("invalid or conflicting realm")
		}
		if value != "" {
			realm = value
		}
	}
	return realm, nil
}

func forwardedQuery(input url.Values, ep endpoint, realm string) string {
	output := url.Values{}
	if ep.path == "/v1/models" && realm == "" && input.Get("merge_realms") == "1" {
		output.Set("merge_realms", "1")
	}
	if strings.HasPrefix(ep.path, "/v1/messages") && input.Get("beta") == "true" {
		output.Set("beta", "true")
	}
	return output.Encode()
}

func readRequest(w http.ResponseWriter, r *http.Request, cfg *Config) ([]byte, string, int) {
	if r.Method == http.MethodGet {
		return nil, "", 0
	}
	maxBytes := int64(cfg.data.MaxBodyMiB) << 20
	if r.ContentLength > maxBytes {
		return nil, "", http.StatusRequestEntityTooLarge
	}
	controller := http.NewResponseController(w)
	_ = controller.SetReadDeadline(time.Now().Add(min(30*time.Second, cfg.timeout)))
	defer controller.SetReadDeadline(time.Time{})
	body := http.MaxBytesReader(w, r.Body, maxBytes)
	defer body.Close()
	raw, err := io.ReadAll(body)
	if err != nil {
		var oversized *http.MaxBytesError
		if errors.As(err, &oversized) {
			return nil, "", http.StatusRequestEntityTooLarge
		}
		var network net.Error
		if errors.As(err, &network) && network.Timeout() {
			return nil, "", http.StatusRequestTimeout
		}
		return nil, "", http.StatusBadRequest
	}
	var fields map[string]json.RawMessage
	if json.Unmarshal(raw, &fields) != nil || fields == nil {
		return nil, "", http.StatusBadRequest
	}
	var model string
	if value, found := fields["model"]; found {
		if json.Unmarshal(value, &model) != nil || !validModel(model) {
			return nil, "", http.StatusBadRequest
		}
	}
	return raw, model, 0
}

func validModel(model string) bool {
	return len(model) <= 256 && strings.IndexFunc(model, func(r rune) bool {
		return r < 32 || r == 127
	}) == -1
}

func effectiveModel(ep endpoint, model string) string {
	if ep.method == http.MethodPost && model == "" {
		return "auto"
	}
	return model
}

func requestError(code int) string {
	switch code {
	case http.StatusRequestEntityTooLarge:
		return "request body exceeds gateway limit"
	case http.StatusRequestTimeout:
		return "request body timed out"
	default:
		return "expected a JSON object with an optional model string"
	}
}

func suppliedKey(headers http.Header) string {
	auth, apiKey := headers.Values("Authorization"), headers.Values("X-Api-Key")
	if len(auth) > 1 || len(apiKey) > 1 {
		return ""
	}
	key := headers.Get("X-Api-Key")
	if len(auth) == 1 {
		parts := strings.Fields(auth[0])
		if len(parts) != 2 || !strings.EqualFold(parts[0], "Bearer") || (key != "" && parts[1] != key) {
			return ""
		}
		key = parts[1]
	}
	return key
}

func identifyKey(cfg *Config, secret string) string {
	sum := sha256.Sum256([]byte(secret))
	result := ""
	for id, expected := range cfg.keys {
		if subtle.ConstantTimeCompare(sum[:], expected[:]) == 1 {
			result = id
		}
	}
	return result
}

var forwardedHeaders = []string{
	"Content-Type", "Accept", "Openai-Beta", "Anthropic-Version", "Anthropic-Beta",
	"X-Conversation-Id", "Conversation-Id", "X-Session-Id", "Session-Id", "X-Qd-Context",
}

func (g *Gateway) open(ctx context.Context, cfg *Config, decision Decision, headers http.Header,
	ep endpoint, query string, body []byte, t *requestTrace, meter *qoder.Meter) (*http.Response, error) {
	var err error
	for _, id := range decision.Upstreams {
		item := cfg.backends[id]
		if item.native {
			values, _ := url.ParseQuery(query)
			t.Attempts++
			t.Upstream = id
			return cfg.native.Call(ctx, qoder.Input{
				Path: ep.path, Realm: decision.Realm, Tenant: t.KeyID, Query: values, Headers: headers, Body: body,
				PolicyKey: cfg.policyKey(t.KeyID), Meter: meter,
			})
		}
		target := *item.origin
		target.Path, target.RawQuery = ep.path, query
		var connected atomic.Bool
		attempt := httptrace.WithClientTrace(ctx, &httptrace.ClientTrace{
			GotConn: func(httptrace.GotConnInfo) { connected.Store(true) },
		})
		req, buildErr := http.NewRequestWithContext(attempt, ep.method, target.String(), bytes.NewReader(body))
		if buildErr != nil {
			return nil, buildErr
		}
		for _, name := range forwardedHeaders {
			for _, value := range headers.Values(name) {
				req.Header.Add(name, value)
			}
		}
		req.Header.Set("Authorization", "Bearer "+item.secret)
		if decision.Realm != "" {
			req.Header.Set("X-Realm", decision.Realm)
		}
		t.Attempts++
		t.Upstream = id
		var resp *http.Response
		resp, err = g.client.Do(req)
		if err == nil {
			return resp, nil
		}
		// Once a connection was acquired, the request may already have been
		// accepted. Sending a second inference request could double-charge it.
		if connected.Load() || ctx.Err() != nil {
			break
		}
	}
	return nil, err
}

func fail(w http.ResponseWriter, ep endpoint, t *requestTrace, code int, message string) {
	t.Status, t.Outcome = code, "gateway_error"
	apiError(w, ep, code, message)
}

func apiError(w http.ResponseWriter, ep endpoint, code int, message string) {
	kind := "api_error"
	switch code {
	case http.StatusUnauthorized:
		kind = "authentication_error"
	case http.StatusForbidden:
		kind = "permission_error"
	case http.StatusTooManyRequests:
		kind = "rate_limit_error"
	default:
		if code < 500 {
			kind = "invalid_request_error"
		}
	}
	body := map[string]any{"error": map[string]string{"type": kind, "message": message}}
	if strings.HasPrefix(ep.path, "/v1/messages") {
		body["type"] = "error"
	}
	jsonReply(w, code, body)
}

func jsonReply(w http.ResponseWriter, code int, body any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(body)
}
