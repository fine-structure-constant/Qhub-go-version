package qoder

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
)

// Decode the actual body received by the local Qoder stand-in, after all
// request transformations. It never contacts an account or external host.
func TestModelSettingsOnWire(t *testing.T) {
	dir := t.TempDir()
	writeFixture(t, dir, "user.json", `{"uid":"test","realm":"cn","accessToken":"fixture"}`)
	type sent struct {
		Key          string
		Window, Copy int
		Effort       string
	}
	received := make(chan sent, 10)
	var catalogCalls atomic.Int32
	p := mockProvider(t, dir, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/qsvr/api/v3/model/list" {
			catalogCalls.Add(1)
			io.WriteString(w, `{"qcode":[
				{"key":"dfmodel","display_name":"DeepSeek-Flash","max_input_tokens":180000,"thinking_config":null,"context_config":null},
				{"key":"live-only","display_name":"Qwen4-Max","maxInputTokens":1000000,"maxOutputTokens":4096,
				"thinking_config":{"disabled":{},"enabled":{"efforts":{"low":{},"high":{"is_default":true},"xhigh":{}}}}}
			]}`)
			return
		}
		raw, _ := io.ReadAll(r.Body)
		n := len(raw) / 3
		plain, err := qoderEncoding.DecodeString(string(raw[len(raw)-n:]) + string(raw[n:len(raw)-n]) + string(raw[:n]))
		type config struct {
			Tokens int `json:"max_input_tokens"`
		}
		var input struct {
			Model   config `json:"model_config"`
			Context struct {
				Extra struct {
					Model config `json:"modelConfig"`
				} `json:"extra"`
			} `json:"chat_context"`
			Params struct {
				Effort    string `json:"reasoning_effort"`
				MaxTokens int    `json:"max_tokens"`
			} `json:"parameters"`
		}
		if err != nil || json.Unmarshal(plain, &input) != nil {
			t.Error("invalid wire request")
		}
		if r.Header.Get("X-Model-Key") == "live-only" && input.Params.MaxTokens != 4096 {
			t.Error("did not use known output cap")
		}
		received <- sent{r.Header.Get("X-Model-Key"), input.Model.Tokens, input.Context.Extra.Model.Tokens, input.Params.Effort}
		io.WriteString(w, "data: "+`{"choices":[{"delta":{"content":"ok"},"finish_reason":"stop"}],"usage":{"prompt_tokens":211083,"prompt_cache_hit_tokens":210944,"completion_tokens":203,"completion_tokens_details":{"reasoning_tokens":45}}}`+"\n\ndata: [DONE]\n\n")
	})
	p.settings.DefaultsFile = filepath.Join(dir, "defaults.local.json")
	ctx := context.Background()
	check := func(body, header string, expected sent) {
		t.Helper()
		var meter Meter
		h := make(http.Header)
		if header != "" {
			h.Set("X-QD-Context", header)
		}
		reply, err := p.Call(ctx, Input{Realm: "cn", Path: "/v1/chat/completions", Body: []byte(`{"messages":[{"role":"user","content":"hello"}],` + body + `}`), Headers: h, Meter: &meter})
		if expected.Key == "" {
			var failure *APIError
			if !errors.As(err, &failure) || failure.Status != 400 || len(received) != 0 {
				t.Fatalf("invalid tier reached upstream: %v", err)
			}
			return
		}
		if err != nil {
			t.Fatal(err)
		}
		defer reply.Body.Close()
		out, err := io.ReadAll(reply.Body)
		if err != nil || !strings.Contains(string(out), `"cached_tokens":210944`) {
			t.Fatalf("missing client cache details: %s", out)
		}
		if got := <-received; got != expected {
			t.Fatalf("got %+v want %+v", got, expected)
		}
		u := meter.Snapshot()
		if u.Window != expected.Window || u.Effort != expected.Effort || *u.Uncached != 139 || *u.CacheRead != 210944 || *u.Reasoning != 45 ||
			reply.Header.Get("X-QD-Context") == "" || !strings.Contains(reply.Header.Get("X-Qoder-Reasoning-Effort"), "sent="+expected.Effort) {
			t.Fatalf("missing diagnostics: %+v", u)
		}
	}
	check(`"model":"Qwen4-Max","reasoning_effort":"high"`, "", sent{"live-only", 1000000, 1000000, "high"})
	check(`"model":"DeepSeek-Flash","reasoning_effort":"xhigh","_qd_context":123`, "", sent{"dfmodel", 1000000, 1000000, "high"})
	check(`"model":"DeepSeek-V4-Pro","reasoning_effort":"low","stream":true`, "400k", sent{"dmodel", 400000, 400000, "high"})
	check(`"model":"Qwen3.8-Max","reasoning_effort":"high"`, "200000", sent{"qmodel_38max", 200000, 200000, "medium"})
	check(`"model":"DeepSeek-Flash"`, "123456", sent{})
	check(`"model":"GLM-5.3","thinking":{"type":"disabled"}`, "", sent{})
	if err := p.SetDefaults("cn", "dfmodel", ModelDefaults{200000, "none"}); err != nil {
		t.Fatal(err)
	}
	check(`"model":"DeepSeek-Flash","thinking":{"type":"enabled"}`, "", sent{"dfmodel", 200000, 200000, "max"})
	if err := p.SetDefaults("cn", "dfmodel", ModelDefaults{400000, "max"}); err != nil {
		t.Fatal(err)
	}
	check(`"model":"DeepSeek-Flash"`, "", sent{"dfmodel", 400000, 400000, "max"})
	check(`"model":"DeepSeek-Flash","thinking":{"type":"disabled"}`, "1M", sent{"dfmodel", 1000000, 1000000, "none"})
	if err := p.SetDefaults("cn", "dfmodel", ModelDefaults{123, "low"}); err == nil {
		t.Fatal("accepted unknown context")
	}
	if err := p.SetDefaults("cn", "dfmodel", ModelDefaults{200000, "medium"}); err == nil {
		t.Fatal("accepted unknown model effort")
	}
	if catalogCalls.Load() != 1 {
		t.Fatal("did not reuse catalog")
	}
	if f := p.lookup("cn", "Qwen4-Max").features(); f.OutputTokens != 4096 || !slices.Equal(f.Efforts, []string{"none", "low", "high", "xhigh"}) {
		t.Fatal(f)
	}
	fresh, err := New(p.settings)
	if err != nil {
		t.Fatal(err)
	}
	defer fresh.CloseIdleConnections()
	f := fresh.lookup("cn", "dfmodel").features()
	if f.CatalogInput != 180000 || f.CatalogWindow != "200K" || f.InputTokens != 400000 || f.Defaults.Effort != "max" || !slices.Equal(f.Windows, []int{200000, 400000, 1000000}) || f.OutputTokens != 0 {
		t.Fatal(f)
	}
	if fresh.lookup("intl", "dfmodel").features().InputTokens != 1000000 {
		t.Fatal("regional defaults leaked")
	}
	if fresh.lookup("cn", "auto").features().InputTokens != 200000 {
		t.Fatal("invented auto capability")
	}
}

// This verifies byte-for-byte history preservation through the relay. It
// does not estimate the tokenizer or establish a real account's budget.
func TestLargeHistory(t *testing.T) {
	dir := t.TempDir()
	writeFixture(t, dir, "user.json", `{"uid":"large","realm":"cn","accessToken":"fixture"}`)
	history := "start " + strings.Repeat("abc ", 1<<20) + " end"
	p := mockProvider(t, dir, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/qsvr/api/v3/model/list" {
			io.WriteString(w, `{"qcode":[]}`)
			return
		}
		wire, err := io.ReadAll(r.Body)
		if err != nil {
			t.Error(err)
			return
		}
		n := len(wire) / 3
		raw, err := qoderEncoding.DecodeString(string(wire[len(wire)-n:]) + string(wire[n:len(wire)-n]) + string(wire[:n]))
		var payload struct {
			Messages []struct{ Content string }
			Model    struct {
				Window int `json:"max_input_tokens"`
			} `json:"model_config"`
		}
		if err != nil || json.Unmarshal(raw, &payload) != nil || len(payload.Messages) != 3 ||
			payload.Messages[0].Content != history || payload.Messages[2].Content != "next" || payload.Model.Window != 1000000 {
			t.Error("large history or its window changed in transit")
		}
		io.WriteString(w, "data: "+`{"choices":[{"delta":{"content":"ok"},"finish_reason":"stop"}]}`+"\n\ndata: [DONE]\n\n")
	})
	body := []byte(`{"model":"DeepSeek-Flash","messages":[{"role":"user","content":"` + history + `"},{"role":"assistant","content":"ok"},{"role":"user","content":"next"}]}`)
	reply, err := p.Call(context.Background(), Input{Path: "/v1/chat/completions", Realm: "cn", Body: body})
	if err != nil {
		t.Fatal(err)
	}
	reply.Body.Close()
	if reply.Header.Get("X-QD-Context") != "1000000" {
		t.Fatal("wrong default window")
	}
}

func TestUsageBreakdown(t *testing.T) {
	for _, body := range []string{
		`{"prompt_tokens":100,"prompt_cache_hit_tokens":75,"cached_tokens":75,"completion_tokens":20,"reasoning_tokens":5}`,
		`{"prompt_tokens":100,"completion_tokens_details":{"cached_tokens":75,"reasoning_tokens":5},"completion_tokens":20}`,
		`{"input_tokens":100,"input_tokens_details":{"cached_tokens":"75"},"output_tokens":20,"output_tokens_details":{"reasoning_tokens":5}}`,
		`{"input_tokens":25,"cache_read_input_tokens":75,"output_tokens":20,"reasoning_tokens":5}`,
		`{"prompt_tokens":100,"cache_read_input_tokens":75,"completion_tokens":20,"reasoning_tokens":5}`,
	} {
		var usage object
		if err := json.Unmarshal([]byte(body), &usage); err != nil {
			t.Fatal(err)
		}
		var m Meter
		m.Observe(usage)
		m.Observe(usage)
		got := m.Snapshot()
		if *got.Input != 100 || *got.Uncached != 25 || *got.CacheRead != 75 || *got.Output != 20 || *got.Reasoning != 5 {
			t.Fatal(body)
		}
	}
	var m Meter
	m.Observe(object{"prompt_tokens": 100.0})
	if m.Snapshot().Uncached != nil {
		t.Fatal("assumed no cache when absent")
	}
	m.Observe(object{"prompt_tokens_details": object{"cached_tokens": 75.0, "cache_write_tokens": 10.0}})
	if *m.Snapshot().Uncached != 15 {
		t.Fatal("split reporting")
	}
	m.Observe(object{"cached_tokens": 101.0})
	if m.Snapshot().Uncached != nil {
		t.Fatal("negative uncached tokens")
	}
	c := newCompletion("abc", "model", "/v1/messages")
	c.consume(object{"usage": object{"prompt_tokens": 100.0, "prompt_cache_hit_tokens": 75.0}})
	c.consume(object{"usage": object{"completion_tokens": 20.0, "reasoning_tokens": 5.0}})
	anthropic := c.anthropicUsage()
	if anthropic["input_tokens"] != int64(25) || anthropic["cache_read_input_tokens"] != int64(75) {
		t.Fatal(anthropic)
	}
	res := c.response("completed", nil)["usage"].(object)
	if res["total_tokens"] != 120 || res["input_tokens_details"].(object)["cached_tokens"] != int64(75) || res["output_tokens_details"].(object)["reasoning_tokens"] != int64(5) {
		t.Fatal(res)
	}
}
