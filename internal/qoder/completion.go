package qoder

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"maps"
	"net/http"
	"strconv"
	"strings"
	"time"
)

func (p *Provider) Call(ctx context.Context, in Input) (*http.Response, error) {
	if in.Path == "/v1/models" {
		return p.listModels(ctx, in), nil
	}
	req, err := normalize(in)
	if err != nil {
		return nil, err
	}
	if in.Path == "/v1/messages/count_tokens" {
		return jsonResponse(http.StatusOK, "", object{"input_tokens": countInput(req)}), nil
	}
	if len(in.Headers.Values("X-QD-Context")) > 1 {
		return nil, &APIError{400, "provide only one X-QD-Context value"}
	}
	// New live-only models should work even if the client never listed them.
	if !p.knownModel("cn", req.Model) && !p.knownModel("intl", req.Model) {
		for _, realm := range []string{"cn", "intl"} {
			if in.Realm == "" || in.Realm == realm {
				p.refreshCatalog(ctx, realm)
			}
		}
	}
	tried := map[string]bool{}
	var last error
	for range p.attemptLimit() {
		a, ok := p.choose(in, req.Model, req.Session, tried)
		if !ok {
			break
		}
		tried[a.UID] = true
		a, err = p.refreshed(ctx, a.UID, false)
		if err != nil || !a.Enabled {
			last = &APIError{503, "a Qoder account needs authorization"}
			continue
		}
		p.refreshCatalog(ctx, a.Realm)
		m := p.lookup(a.Realm, req.Model)
		if m.Key == "" {
			last = &APIError{400, "the requested model is absent from the Qoder catalog for this realm"}
			continue
		}
		if m.Enabled != nil && !*m.Enabled {
			return nil, &APIError{403, "the requested Qoder model is disabled"}
		}
		if m.Name == "" {
			m.Name = m.Key
		}
		f := m.features()
		contextTokens, err := f.contextFor(in.Headers.Get("X-QD-Context"))
		if err != nil {
			return nil, err
		}
		requested := text(req.Params["reasoning_effort"])
		if requested == "" && req.ThinkingEnabled {
			requested = "enabled"
		}
		effort, err := f.effortFor(requested, m.deepSeek())
		if err != nil {
			return nil, err
		}
		// Resolve from the original request on every account/realm attempt.
		m.InputTokens = contextTokens
		outgoing := req
		outgoing.Params = maps.Clone(req.Params)
		if n, ok := req.Params["max_tokens"].(float64); ok && f.OutputTokens > 0 {
			outgoing.Params["max_tokens"] = min(n, float64(f.OutputTokens))
		}
		delete(outgoing.Params, "reasoning_effort")
		if effort != "" {
			outgoing.Params["reasoning_effort"] = effort
		}
		body, err := requestBody(outgoing, a, m, in.Tenant)
		if err != nil {
			return nil, err
		}
		in.Meter.setParameters(contextTokens, requested, effort)
		upstream, err := p.postInference(ctx, a, m.Key, body)
		if err != nil {
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			return nil, &APIError{502, "could not start Qoder inference"}
		}
		if upstream.StatusCode != http.StatusOK {
			upstream.Body.Close()
			switch upstream.StatusCode {
			case http.StatusUnauthorized:
				p.markCooldown(a.UID, 45*time.Second)
				last = &APIError{503, "Qoder rejected an account credential"}
				continue
			case http.StatusTooManyRequests:
				p.markCooldown(a.UID, retryDelay(upstream.Header.Get("Retry-After")))
				last = &APIError{429, "Qoder rate limited the account"}
				continue
			case http.StatusForbidden:
				return nil, &APIError{403, "Qoder refused this inference request"}
			case http.StatusBadRequest:
				return nil, &APIError{400, "Qoder rejected the inference parameters"}
			default:
				return nil, &APIError{502, "Qoder inference returned HTTP " + strconv.Itoa(upstream.StatusCode)}
			}
		}
		in.Meter.selectAccount(m.publicID(), a.UID)
		reply, err := p.complete(upstream, a, req, in)
		if err == nil {
			if contextTokens > 0 {
				reply.Header.Set("X-QD-Context", strconv.Itoa(contextTokens))
			}
			if requested == "" {
				requested = "absent"
			}
			if effort == "" {
				effort = "absent"
			}
			reply.Header.Set("X-Qoder-Reasoning-Effort", "requested="+requested+"; sent="+effort)
		}
		return reply, err
	}
	if last == nil {
		last = &APIError{503, "no eligible Qoder account for the requested route"}
	}
	return nil, last
}

func retryDelay(value string) time.Duration {
	if seconds, err := strconv.Atoi(value); err == nil && seconds > 0 {
		return time.Duration(min(seconds, 600)) * time.Second
	}
	return 30 * time.Second
}

func jsonResponse(status int, realm string, body any) *http.Response {
	encoded, _ := compactJSON(body)
	head := make(http.Header)
	head.Set("Content-Type", "application/json")
	if realm != "" {
		head.Set("X-Qoder-Realm", realm)
	}
	return &http.Response{
		StatusCode: status, Header: head, Body: io.NopCloser(bytes.NewReader(encoded)), ContentLength: int64(len(encoded)),
	}
}

func (p *Provider) complete(upstream *http.Response, a account, req chatRequest, in Input) (*http.Response, error) {
	id, err := randomUUID()
	if err != nil {
		upstream.Body.Close()
		return nil, err
	}
	out := newCompletion(id, req.Model, in.Path)
	out.meter = in.Meter
	if !req.Stream {
		defer upstream.Body.Close()
		if err := readQoderStream(upstream.Body, out.consume, nil); err != nil {
			p.noteStreamError(a, err)
			return nil, err
		}
		return jsonResponse(http.StatusOK, a.Realm, out.final()), nil
	}
	reader, writer := io.Pipe()
	out.writer = writer
	go func() {
		defer upstream.Body.Close()
		defer writer.Close()
		if err := out.start(); err != nil {
			return
		}
		if err := readQoderStream(upstream.Body, out.consume, func() error {
			_, err := io.WriteString(writer, ": ping\n\n")
			return err
		}); err != nil {
			p.noteStreamError(a, err)
			var failure *APIError
			if errors.As(err, &failure) {
				out.meter.failStream(failure.Status)
			}
			_ = out.fail(err)
			return
		}
		_ = out.finishStream()
	}()
	return &http.Response{
		StatusCode: http.StatusOK, Body: reader, ContentLength: -1,
		Header: http.Header{"Content-Type": {"text/event-stream; charset=utf-8"}, "X-Qoder-Realm": {a.Realm}, "X-Accel-Buffering": {"no"}},
	}, nil
}

func (p *Provider) noteStreamError(a account, err error) {
	var failure *APIError
	if errors.As(err, &failure) && failure.Status == 429 {
		p.markCooldown(a.UID, 30*time.Second)
	}
}

func readQoderStream(reader io.Reader, consume func(object) error, heartbeat func() error) error {
	scanner := bufio.NewScanner(reader)
	scanner.Buffer(make([]byte, 32<<10), 4<<20)
	seen, finished := false, false
	for scanner.Scan() {
		line := bytes.TrimSpace(scanner.Bytes())
		if heartbeat != nil && bytes.HasPrefix(line, []byte(":")) {
			if err := heartbeat(); err != nil {
				return err
			}
		}
		if !bytes.HasPrefix(line, []byte("data:")) {
			continue
		}
		raw := bytes.TrimSpace(line[len("data:"):])
		if bytes.Equal(raw, []byte("[DONE]")) {
			finished = true
			break
		}
		var envelope map[string]json.RawMessage
		if json.Unmarshal(raw, &envelope) != nil {
			return &APIError{502, "invalid event in Qoder inference stream"}
		}
		status := strings.Trim(string(envelope["statusCodeValue"]), `"`)
		if status != "" && status != "null" && status != "200" {
			code := http.StatusBadGateway
			if status == "429" || status == "403" && bytes.Contains(envelope["body"], []byte("10605")) {
				code = http.StatusTooManyRequests
			}
			detail := "Qoder inference stream reported status " + safeStatus(status)
			if status == "400" {
				code = http.StatusBadRequest
				detail += inputHint(envelope["body"])
			}
			return &APIError{code, detail}
		}
		if body, ok := envelope["body"]; ok {
			var inner string
			if json.Unmarshal(body, &inner) == nil {
				if inner == "[DONE]" {
					finished = true
					break
				}
				raw = []byte(inner)
			} else {
				raw = body
			}
		}
		var chunk object
		if json.Unmarshal(raw, &chunk) != nil || chunk == nil {
			return &APIError{502, "invalid payload in Qoder inference stream"}
		}
		if chunk["error"] != nil {
			return &APIError{502, "Qoder inference stream reported an error"}
		}
		if len(objects(chunk["choices"])) > 0 || chunk["usage"] != nil {
			seen = true
		}
		for _, item := range objects(chunk["choices"]) {
			finished = finished || text(item["finish_reason"]) != ""
		}
		if err := consume(chunk); err != nil {
			return err
		}
	}
	if scanner.Err() != nil {
		return &APIError{502, "Qoder inference stream was interrupted"}
	}
	if !seen || !finished {
		return &APIError{502, "Qoder inference stream ended without a complete result"}
	}
	return nil
}

// The upstream detail can quote messages or tool results. Only return fixed
// hints when the error mentions a known parameter.
func inputHint(body []byte) string {
	s := strings.ToLower(string(body))
	switch {
	case strings.Contains(s, "reasoning_content"):
		return " (check reasoning_content in assistant history)"
	case strings.Contains(s, "reasoning_effort"):
		return " (check reasoning_effort for this model)"
	case strings.Contains(s, "content") && strings.Contains(s, "null"):
		return " (check null message content)"
	case strings.Contains(s, "tool_call"):
		return " (check tool_calls and matching tool_call_id values)"
	case strings.Contains(s, "context_length") || strings.Contains(s, "max_tokens"):
		return " (check context length and output token limit)"
	}
	return ""
}

func safeStatus(value string) string {
	if n, err := strconv.Atoi(value); err == nil && n >= 100 && n <= 99999 {
		return strconv.Itoa(n)
	}
	return "unknown"
}

type contentPiece struct {
	kind, id, name string
	value          strings.Builder
}

type completion struct {
	id, model, path, stop string
	created               int64
	writer                io.Writer
	usage                 object
	meter                 *Meter
	seq                   int
	blocks                []*contentPiece
	tools                 map[int]int
	textIndex             int
	reasoning             strings.Builder
}

func newCompletion(id, model, path string) *completion {
	prefix := "chatcmpl-"
	switch path {
	case "/v1/responses":
		prefix = "resp_"
	case "/v1/messages":
		prefix = "msg_"
	}
	return &completion{
		id: prefix + strings.ReplaceAll(id, "-", ""), model: model, path: path, created: time.Now().Unix(),
		stop: "stop", usage: object{}, textIndex: -1, tools: make(map[int]int),
	}
}

func (c *completion) consume(chunk object) error {
	if usage, ok := chunk["usage"].(object); ok {
		// Chunks may carry disjoint parts of usage. Merge cumulative
		// snapshots by field, never by addition.
		for key, v := range usage {
			if nested, ok := v.(object); ok {
				if old, ok := c.usage[key].(object); ok {
					maps.Copy(old, nested)
					continue
				}
			}
			if v != nil {
				c.usage[key] = v
			}
		}
		c.meter.Observe(usage)
		chunk["usage"] = c.chatUsage()
	}
	for _, choice := range objects(chunk["choices"]) {
		if stop := text(choice["finish_reason"]); stop != "" {
			c.stop = stop
		}
		delta, _ := choice["delta"].(object)
		if reasoning := text(delta["reasoning_content"]); reasoning != "" && c.path == "/v1/chat/completions" && c.writer == nil {
			c.reasoning.WriteString(reasoning)
		}
		if value := text(delta["content"]); value != "" {
			if c.textIndex < 0 {
				idx, err := c.addBlock(&contentPiece{kind: "text", id: "msg_" + c.id})
				if err != nil {
					return err
				}
				c.textIndex = idx
			}
			if err := c.appendBlock(c.textIndex, value); err != nil {
				return err
			}
		}
		for _, tool := range objects(delta["tool_calls"]) {
			index, _ := tool["index"].(float64)
			fn, _ := tool["function"].(object)
			if _, ok := c.tools[int(index)]; !ok {
				id := text(tool["id"])
				if id == "" {
					id = "call_" + c.id + "_" + strconv.Itoa(int(index))
				}
				idx, err := c.addBlock(&contentPiece{kind: "tool", id: id, name: text(fn["name"])})
				if err != nil {
					return err
				}
				c.tools[int(index)] = idx
				if text(tool["id"]) == "" {
					tool["id"] = id
				}
			}
			indexOut := c.tools[int(index)]
			if c.blocks[indexOut].name == "" {
				c.blocks[indexOut].name = text(fn["name"])
			}
			if err := c.appendBlock(indexOut, text(fn["arguments"])); err != nil {
				return err
			}
		}
	}
	if c.writer != nil && c.path == "/v1/chat/completions" {
		chunk["id"], chunk["model"] = c.id, c.model
		return c.event("", chunk)
	}
	return nil
}

func (c *completion) event(name string, value object) error {
	if c.writer == nil {
		return nil
	}
	if name != "" {
		value["type"] = name
		if c.path == "/v1/responses" {
			value["sequence_number"] = c.seq
			c.seq++
		}
		if _, err := io.WriteString(c.writer, "event: "+name+"\n"); err != nil {
			return err
		}
	}
	encoded, err := compactJSON(value)
	if err != nil {
		return err
	}
	_, err = c.writer.Write(append(append([]byte("data: "), encoded...), '\n', '\n'))
	return err
}

func (c *completion) start() error {
	switch c.path {
	case "/v1/responses":
		return c.event("response.created", object{"response": c.response("in_progress", []object{})})
	case "/v1/messages":
		return c.event("message_start", object{"message": c.message([]object{}, nil)})
	}
	return nil
}

func (c *completion) addBlock(piece *contentPiece) (int, error) {
	index := len(c.blocks)
	c.blocks = append(c.blocks, piece)
	switch c.path {
	case "/v1/responses":
		if err := c.event("response.output_item.added", object{"output_index": index, "item": responseItem(piece, "in_progress")}); err != nil {
			return index, err
		}
		if piece.kind == "text" {
			return index, c.event("response.content_part.added", object{
				"output_index": index, "item_id": piece.id, "content_index": 0, "part": responseText(""),
			})
		}
	case "/v1/messages":
		block := object{"type": "text", "text": ""}
		if piece.kind == "tool" {
			block = object{"type": "tool_use", "id": piece.id, "name": piece.name, "input": object{}}
		}
		return index, c.event("content_block_start", object{"index": index, "content_block": block})
	}
	return index, nil
}

func (c *completion) appendBlock(index int, value string) error {
	if value == "" {
		return nil
	}
	piece := c.blocks[index]
	if c.writer == nil || c.path != "/v1/chat/completions" {
		piece.value.WriteString(value)
	}
	switch c.path {
	case "/v1/responses":
		if piece.kind == "tool" {
			return c.event("response.function_call_arguments.delta", object{"item_id": piece.id, "output_index": index, "delta": value})
		}
		return c.event("response.output_text.delta", object{"item_id": piece.id, "output_index": index, "content_index": 0, "delta": value, "logprobs": []any{}})
	case "/v1/messages":
		delta := object{"type": "text_delta", "text": value}
		if piece.kind == "tool" {
			delta = object{"type": "input_json_delta", "partial_json": value}
		}
		return c.event("content_block_delta", object{"index": index, "delta": delta})
	}
	return nil
}

func (c *completion) finishStream() error {
	switch c.path {
	case "/v1/responses":
		for index, item := range c.blocks {
			data := object{"item_id": item.id, "output_index": index}
			if item.kind == "tool" {
				data["arguments"], data["name"] = item.value.String(), item.name
				if err := c.event("response.function_call_arguments.done", data); err != nil {
					return err
				}
			} else {
				data["content_index"], data["text"], data["logprobs"] = 0, item.value.String(), []any{}
				if err := c.event("response.output_text.done", data); err != nil {
					return err
				}
				if err := c.event("response.content_part.done", object{
					"item_id": item.id, "output_index": index, "content_index": 0, "part": responseText(item.value.String()),
				}); err != nil {
					return err
				}
			}
			if err := c.event("response.output_item.done", object{"output_index": index, "item": responseItem(item, "completed")}); err != nil {
				return err
			}
		}
		result := c.final()
		return c.event("response."+text(result["status"]), object{"response": result})
	case "/v1/messages":
		for index := range c.blocks {
			if err := c.event("content_block_stop", object{"index": index}); err != nil {
				return err
			}
		}
		if err := c.event("message_delta", object{
			"delta": object{"stop_reason": c.stopReason(), "stop_sequence": nil}, "usage": c.anthropicUsage(),
		}); err != nil {
			return err
		}
		return c.event("message_stop", object{})
	default:
		_, err := io.WriteString(c.writer, "data: [DONE]\n\n")
		return err
	}
}

func (c *completion) fail(err error) error {
	payload := object{"type": "api_error", "message": err.Error()}
	switch c.path {
	case "/v1/responses":
		response := c.response("failed", []object{})
		response["error"] = payload
		return c.event("response.failed", object{"response": response})
	case "/v1/messages":
		return c.event("error", object{"error": payload})
	default:
		return c.event("", object{"error": payload})
	}
}

func responseText(value string) object {
	return object{"type": "output_text", "text": value, "annotations": []any{}, "logprobs": []any{}}
}

func responseItem(piece *contentPiece, status string) object {
	if piece.kind == "tool" {
		return object{"type": "function_call", "id": piece.id, "call_id": piece.id, "status": status,
			"name": piece.name, "arguments": piece.value.String()}
	}
	content := []object{}
	if status != "in_progress" {
		content = append(content, responseText(piece.value.String()))
	}
	return object{"type": "message", "id": piece.id, "role": "assistant", "status": status, "content": content}
}

func (c *completion) response(status string, output []object) object {
	value := object{
		"id": c.id, "object": "response", "created_at": c.created, "status": status,
		"model": c.model, "output": output, "error": nil, "incomplete_details": nil,
	}
	if status == "incomplete" {
		value["incomplete_details"] = object{"reason": "max_output_tokens"}
	}
	if status == "completed" || status == "incomplete" {
		usage := object{"input_tokens": c.tokens("prompt_tokens"), "output_tokens": c.tokens("completion_tokens"),
			"total_tokens": c.tokens("prompt_tokens") + c.tokens("completion_tokens")}
		read, write, reasoning := details(c.usage)
		if read != nil || write != nil {
			usage["input_tokens_details"] = cacheDetails(nil, read, write)
		}
		if reasoning != nil {
			usage["output_tokens_details"] = object{"reasoning_tokens": *reasoning}
		}
		value["usage"] = usage
	}
	return value
}

func (c *completion) message(content []object, stop any) object {
	return object{"id": c.id, "type": "message", "role": "assistant", "model": c.model,
		"content": content, "stop_reason": stop, "stop_sequence": nil, "usage": c.anthropicUsage()}
}

func (c *completion) stopReason() string {
	switch c.stop {
	case "length":
		return "max_tokens"
	case "tool_calls", "function_call":
		return "tool_use"
	}
	if len(c.tools) > 0 {
		return "tool_use"
	}
	return "end_turn"
}

func (c *completion) tokens(key string) int {
	return int(countValue(tokenCount(c.usage[key])))
}

func cacheDetails(base object, read, write *int64) object {
	out := object{}
	maps.Copy(out, base)
	if read != nil {
		out["cached_tokens"] = *read
	}
	if write != nil {
		out["cache_write_tokens"] = *write
	}
	return out
}

func (c *completion) chatUsage() object {
	out := maps.Clone(c.usage)
	read, write, reasoning := details(c.usage)
	if read != nil || write != nil {
		base, _ := out["prompt_tokens_details"].(object)
		out["prompt_tokens_details"] = cacheDetails(base, read, write)
	}
	if reasoning != nil {
		base, _ := out["completion_tokens_details"].(object)
		extra := object{}
		maps.Copy(extra, base)
		extra["reasoning_tokens"] = *reasoning
		out["completion_tokens_details"] = extra
	}
	return out
}

func (c *completion) anthropicUsage() object {
	input := int64(c.tokens("prompt_tokens"))
	read, write, _ := details(c.usage)
	out := object{"input_tokens": input, "output_tokens": c.tokens("completion_tokens")}
	if cached := countValue(read) + countValue(write); cached <= input {
		out["input_tokens"] = input - cached
		if read != nil {
			out["cache_read_input_tokens"] = *read
		}
		if write != nil {
			out["cache_creation_input_tokens"] = *write
		}
	}
	return out
}

func (c *completion) final() object {
	switch c.path {
	case "/v1/responses":
		result := make([]object, 0, len(c.blocks))
		for _, item := range c.blocks {
			result = append(result, responseItem(item, "completed"))
		}
		status := "completed"
		if c.stop == "length" {
			status = "incomplete"
		}
		return c.response(status, result)
	case "/v1/messages":
		result := make([]object, 0, len(c.blocks))
		for _, block := range c.blocks {
			if block.kind == "tool" {
				var args object
				if json.Unmarshal([]byte(block.value.String()), &args) != nil || args == nil {
					args = object{}
				}
				result = append(result, object{"type": "tool_use", "id": block.id, "name": block.name, "input": args})
			} else {
				result = append(result, object{"type": "text", "text": block.value.String()})
			}
		}
		return c.message(result, c.stopReason())
	default:
		message := object{"role": "assistant", "content": ""}
		var tools []object
		for _, block := range c.blocks {
			if block.kind == "tool" {
				tools = append(tools, toolCall(block.id, block.name, block.value.String()))
			} else {
				message["content"] = block.value.String()
			}
		}
		if len(tools) > 0 {
			message["tool_calls"] = tools
		}
		if c.reasoning.Len() > 0 {
			message["reasoning_content"] = c.reasoning.String()
		}
		return object{"id": c.id, "object": "chat.completion", "model": c.model, "created": c.created,
			"choices": []object{{"index": 0, "finish_reason": c.stop, "message": message}}, "usage": c.chatUsage()}
	}
}
