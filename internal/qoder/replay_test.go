package qoder

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"testing"
)

func TestToolReplayFromHarness(t *testing.T) {
	const input = `{
		"model":"DeepSeek-Flash", "stream":true, "reasoning_effort":"high",
		"messages":[
			{"role":"user","content":"run"},
			{"role":"assistant","content":"checking","reasoning_content":"first",
			 "tool_calls":[{"id":"call_1","type":"function","function":{"name":"skill","arguments":"{}"}}]},
			{"role":"tool","tool_call_id":"call_1","content":"ok"},
			{"role":"assistant","content":null,"reasoning_content":"second",
			 "tool_calls":[{"id":"call_a","type":"function","function":{"name":"read","arguments":"{}"}},
			               {"id":"call_b","type":"function","function":{"name":"read","arguments":"{}"}}]},
			{"role":"tool","tool_call_id":"call_a","content":"result a"},
			{"role":"tool","tool_call_id":"call_b","content":"result b"}
		]
	}`
	req, err := normalize(Input{Path: "/v1/chat/completions", Body: []byte(input)})
	if err != nil {
		t.Fatal(err)
	}
	raw, err := requestBody(req, account{}, model{Key: "dfmodel", Name: req.Model}, "tenant")
	if err != nil {
		t.Fatal(err)
	}
	var got struct {
		Messages   []object
		Parameters object
	}
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatal(err)
	}
	if got.Parameters["reasoning_effort"] != "high" || req.Messages[3]["content"] != nil {
		t.Fatal("lost effort or mutated caller history")
	}
	// No change to reasoning, call order, arguments, IDs or result content.
	req.Messages[3]["content"] = ""
	if !reflect.DeepEqual(got.Messages, req.Messages) {
		t.Fatalf("unexpected replay: %#v", got.Messages)
	}
}

func TestToolReplayWithoutReasoning(t *testing.T) {
	messages := []object{
		{"role": "assistant", "tool_calls": []object{toolCall("1", "read", "{}")}},
		{"role": "tool", "tool_call_id": "1", "content": nil},
		{"role": "assistant", "reasoning": "saved", "content": "ok"},
		{"role": "assistant", "reasoning": "ignored", "reasoning_content": "primary", "content": "test"},
		{"role": "tool", "tool_call_id": "2", "content": []any{object{"type": "text", "text": "test"}, object{"type": "image_url", "image_url": "example"}}},
	}
	for _, m := range []model{{Key: "dmodel"}, {Name: "DeepSeek-Flash"}} {
		got := replayMessages(messages, m, false)
		if got[0]["content"] != "" || got[1]["content"] != "" || got[0]["reasoning_content"] != "" ||
			got[2]["reasoning_content"] != "saved" || got[3]["reasoning_content"] != "primary" ||
			!reflect.DeepEqual(got[4], messages[4]) {
			t.Fatalf("bad replay: %#v", got)
		}
	}
	plain := []object{{"role": "assistant", "content": "ok"}}
	if replayMessages(plain, model{Key: "dfmodel"}, true)[0]["reasoning_content"] != "" || plain[0]["reasoning_content"] != nil {
		t.Fatal("missing field for history before the first tool call, or mutated history")
	}
	other := replayMessages(messages, model{Key: "qfmodel"}, false)
	if _, present := other[0]["reasoning_content"]; present || !reflect.DeepEqual(other[2], messages[2]) {
		t.Fatalf("unexpected DeepSeek fields for another model: %#v", other)
	}
}

func TestThinkingOptions(t *testing.T) {
	for _, tt := range []struct {
		fields string
		want   any
	}{
		{`"reasoning_effort":"high"`, "high"},
		{`"reasoning_effort":"off"`, "none"},
		{`"reasoning":{"effort":"max"}`, "max"},
		{`"output_config":{"effort":"high"}`, "high"},
		{`"thinking":{"type":"disabled"},"reasoning_effort":"high"`, "none"},
		{`"thinking":{"type":"enabled"}`, nil},
		{`"extra_body":{"enable_thinking":false}`, "none"},
		{`"reasoning_effort":"low","extra_body":{"thinking":{"type":"disabled"}}`, "low"},
	} {
		req, err := normalize(Input{Path: "/v1/responses", Body: []byte(`{"input":"test",` + tt.fields + `}`)})
		if err != nil || req.Params["reasoning_effort"] != tt.want {
			t.Errorf("%s: got %v (%v), want %v", tt.fields, req.Params, err, tt.want)
		}
	}
}

func TestCatalogEffortMetadata(t *testing.T) {
	p, err := New(Settings{AccountsDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	defer p.CloseIdleConnections()
	resp, err := p.Call(context.Background(), Input{Path: "/v1/models", Realm: "cn"})
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var result struct{ Data []ModelView }
	if err := json.NewDecoder(resp.Body).Decode(&result); err != nil {
		t.Fatal(err)
	}
	want := map[string][]string{
		"DeepSeek-Flash":  {"none", "low", "high", "max"},
		"DeepSeek-V4-Pro": {"none", "high", "max"},
		"GLM-5.3-Flash":   {"high", "max"},
		"auto":            nil,
	}
	for _, m := range result.Data {
		if levels, ok := want[m.ID]; ok {
			if !slices.Equal(m.Efforts, levels) || (len(levels) > 0 && m.InputTokens == 0) {
				t.Errorf("%s: unexpected catalog metadata %#v", m.ID, m)
			}
			delete(want, m.ID)
		}
	}
	if len(want) > 0 {
		t.Fatalf("missing models: %v", want)
	}
}

func TestStreamFailureRedactionAndUsage(t *testing.T) {
	const event = "data: " + `{"statusCodeValue":400,"body":{"message":"reasoning_content missing for tool_call_id PRIVATE_RESULT"}}` + "\n\n"
	p := &Provider{}
	for _, stream := range []bool{false, true} {
		var meter Meter
		up := &http.Response{Body: io.NopCloser(strings.NewReader(event))}
		reply, err := p.complete(up, account{}, chatRequest{Stream: stream}, Input{Path: "/v1/chat/completions", Meter: &meter})
		var detail string
		if stream {
			if err != nil {
				t.Fatal(err)
			}
			body, err := io.ReadAll(reply.Body)
			reply.Body.Close()
			if err != nil || meter.Snapshot().StreamError != 400 || strings.Contains(string(body), "[DONE]") {
				t.Fatal("failed stream counted as success")
			}
			detail = string(body)
		} else {
			var failure *APIError
			if !errors.As(err, &failure) || failure.Status != 400 {
				t.Fatalf("unexpected error: %v", err)
			}
			detail = failure.Detail
		}
		if !strings.Contains(detail, "status 400") || !strings.Contains(detail, "reasoning_content") || strings.Contains(detail, "PRIVATE_RESULT") {
			t.Fatalf("unsafe or missing error hint: %s", detail)
		}
	}
}
