package qoder

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"
	"unicode/utf8"
)

type object = map[string]any

type chatRequest struct {
	Model           string
	Stream          bool
	Messages        []object
	Tools           []object
	Params          object
	Session         string
	ThinkingEnabled bool
}

func normalize(in Input) (chatRequest, error) {
	var payload object
	if err := json.Unmarshal(in.Body, &payload); err != nil || payload == nil {
		return chatRequest{}, &APIError{400, "expected a JSON inference request"}
	}
	req := chatRequest{
		Model: text(payload["model"]), Stream: payload["stream"] == true, Params: object{},
		Session: sessionKey(in, payload),
	}
	if req.Model == "" {
		req.Model = "auto"
	}
	switch in.Path {
	case "/v1/responses":
		if text(payload["previous_response_id"]) != "" {
			return req, &APIError{400, "send conversation history in input for this provider"}
		}
		req.Messages = fromResponses(payload)
	case "/v1/messages", "/v1/messages/count_tokens":
		req.Messages = fromMessages(payload)
	default:
		req.Messages = objects(payload["messages"])
	}
	if len(req.Messages) == 0 {
		return req, &APIError{400, "a message or input is required"}
	}
	req.Messages = mergeSystem(req.Messages)
	for _, key := range []string{"temperature", "top_p", "frequency_penalty", "presence_penalty", "stop", "seed"} {
		if value, ok := payload[key]; ok {
			req.Params[key] = value
		}
	}
	if stop, ok := payload["stop_sequences"]; ok {
		req.Params["stop"] = stop
	}
	effort, enabled := reasoningEffort(payload)
	req.ThinkingEnabled = enabled
	if effort != "" {
		req.Params["reasoning_effort"] = effort
	}
	req.Params["max_tokens"] = float64(32768)
	for _, key := range []string{"max_tokens", "max_completion_tokens", "max_output_tokens"} {
		if n, ok := payload[key].(float64); ok && n > 0 {
			req.Params["max_tokens"] = n
		}
	}
	for _, tool := range objects(payload["tools"]) {
		switch {
		case tool["type"] == "function" && tool["function"] != nil:
			req.Tools = append(req.Tools, tool)
		case text(tool["name"]) != "" && (tool["type"] == nil || tool["type"] == "function"):
			fn := object{"name": tool["name"]}
			for _, key := range []string{"description", "parameters", "strict"} {
				if value, ok := tool[key]; ok {
					fn[key] = value
				}
			}
			if schema := tool["input_schema"]; schema != nil {
				fn["parameters"] = schema
			}
			req.Tools = append(req.Tools, object{"type": "function", "function": fn})
		}
	}
	if value := toolChoice(payload["tool_choice"]); value != nil {
		req.Params["tool_choice"] = value
	}
	return req, nil
}

// A pi-ai OpenAI profile can send reasoning_effort directly, or use
// DeepSeek's thinking switch alongside it. Explicit off wins within a layer.
func reasoningEffort(payload object) (string, bool) {
	extra, _ := payload["extra_body"].(object)
	for _, src := range []object{payload, extra} {
		reasoning, _ := src["reasoning"].(object)
		thinking, _ := src["thinking"].(object)
		output, _ := src["output_config"].(object)
		if src["thinking"] == false || src["enable_thinking"] == false || reasoning["enabled"] == false ||
			thinking["type"] == "disabled" {
			return "none", false
		}
		for _, candidate := range []any{src["reasoning_effort"], reasoning["effort"], thinking["effort"], output["effort"]} {
			switch value := strings.ToLower(strings.TrimSpace(text(candidate))); value {
			case "":
				continue
			case "off", "disabled", "none":
				return "none", false
			default:
				return value, true
			}
		}
		if src["thinking"] == true || src["enable_thinking"] == true || reasoning["enabled"] == true || thinking["type"] == "enabled" {
			return "", true
		}
	}
	return "", false
}

func toolChoice(raw any) any {
	switch choice := raw.(type) {
	case string:
		return choice
	case object:
		switch choice["type"] {
		case "auto", "none":
			return choice["type"]
		case "any":
			return "required"
		case "tool", "function":
			if name := text(choice["name"]); name != "" {
				return object{"type": "function", "function": object{"name": name}}
			}
			if choice["function"] != nil {
				return choice
			}
		}
	}
	return nil
}

func sessionKey(in Input, payload object) string {
	for _, name := range []string{"X-Conversation-Id", "Conversation-Id", "X-Session-Id", "Session-Id"} {
		if key := in.Headers.Get(name); key != "" && len(key) <= 256 {
			return key
		}
	}
	metadata, _ := payload["metadata"].(object)
	for _, value := range []any{payload["conversation_id"], payload["session_id"], metadata["conversation_id"]} {
		if key := text(value); key != "" && len(key) <= 256 {
			return key
		}
	}
	return ""
}

func fromResponses(payload object) []object {
	var output []object
	if text(payload["instructions"]) != "" {
		output = append(output, object{"role": "system", "content": payload["instructions"]})
	}
	if input, ok := payload["input"].(string); ok {
		return append(output, object{"role": "user", "content": input})
	}
	for _, item := range objects(payload["input"]) {
		switch item["type"] {
		case "function_call":
			output = append(output, object{"role": "assistant", "content": "", "tool_calls": []object{
				toolCall(text(item["call_id"]), text(item["name"]), text(item["arguments"])),
			}})
		case "function_call_output":
			output = append(output, object{"role": "tool", "tool_call_id": item["call_id"], "content": asText(item["output"])})
		default:
			if text(item["role"]) != "" {
				output = append(output, object{"role": item["role"], "content": contentParts(item["content"])})
			}
		}
	}
	return output
}

func fromMessages(payload object) []object {
	var output []object
	if system := asText(payload["system"]); system != "" {
		output = append(output, object{"role": "system", "content": system})
	}
	for _, message := range objects(payload["messages"]) {
		parts := objects(message["content"])
		if parts == nil {
			output = append(output, message)
			continue
		}
		var normal, calls []object
		for _, part := range parts {
			switch part["type"] {
			case "tool_use":
				args, _ := compactJSON(part["input"])
				calls = append(calls, toolCall(text(part["id"]), text(part["name"]), string(args)))
			case "tool_result":
				output = append(output, object{"role": "tool", "tool_call_id": part["tool_use_id"], "content": asText(part["content"])})
			case "text", "image":
				normal = append(normal, part)
			}
		}
		if len(normal)+len(calls) > 0 {
			row := object{"role": message["role"], "content": contentParts(normal)}
			if len(calls) > 0 {
				row["tool_calls"] = calls
			}
			output = append(output, row)
		}
	}
	return output
}

func contentParts(raw any) any {
	if plain, ok := raw.(string); ok {
		return plain
	}
	var output []object
	for _, part := range objects(raw) {
		switch part["type"] {
		case "text", "input_text", "output_text":
			output = append(output, object{"type": "text", "text": part["text"]})
		case "input_image":
			output = append(output, object{"type": "image_url", "image_url": object{"url": part["image_url"]}})
		case "image_url":
			output = append(output, part)
		case "image":
			source, _ := part["source"].(object)
			address := text(source["url"])
			if source["type"] == "base64" {
				address = "data:" + text(source["media_type"]) + ";base64," + text(source["data"])
			}
			if address != "" {
				output = append(output, object{"type": "image_url", "image_url": object{"url": address}})
			}
		}
	}
	if len(output) == 0 {
		return ""
	}
	return output
}

func mergeSystem(messages []object) []object {
	var system []string
	result := make([]object, 0, len(messages))
	for _, message := range messages {
		switch message["role"] {
		case "system", "developer":
			if value := asText(message["content"]); value != "" {
				system = append(system, value)
			}
		default:
			result = append(result, message)
		}
	}
	if len(system) > 0 {
		result = append([]object{{"role": "system", "content": strings.Join(system, "\n\n")}}, result...)
	}
	return result
}

func toolCall(id, name, args string) object {
	return object{"id": id, "type": "function", "function": object{"name": name, "arguments": args}}
}

func objects(value any) []object {
	switch values := value.(type) {
	case []object:
		return values
	case []any:
		result := make([]object, 0, len(values))
		for _, item := range values {
			if row, ok := item.(object); ok {
				result = append(result, row)
			}
		}
		return result
	}
	return nil
}

func text(value any) string {
	result, _ := value.(string)
	return result
}

func asText(value any) string {
	if plain, ok := value.(string); ok {
		return plain
	}
	var items []string
	for _, part := range objects(value) {
		if value := text(part["text"]); value != "" {
			items = append(items, value)
		}
	}
	return strings.Join(items, "\n")
}

// pi-ai emits a null body for an assistant turn containing only tool calls.
// Some Qoder converters drop that turn, orphaning the next tool results.
// Preserve the original order, IDs and reasoning even for parallel calls.
func replayMessages(messages []object, m model, toolsDeclared bool) []object {
	deepseek := m.deepSeek()
	hasTools := toolsDeclared || deepseek && slices.ContainsFunc(messages, func(msg object) bool { return msg["role"] == "tool" || len(objects(msg["tool_calls"])) > 0 })
	out := make([]object, len(messages))
	for i, previous := range messages {
		out[i] = previous
		assistant := previous["role"] == "assistant"
		if !assistant && previous["role"] != "tool" {
			continue
		}
		row := maps.Clone(previous)
		out[i] = row
		hasCalls := len(objects(row["tool_calls"])) > 0
		if row["content"] == nil && (!assistant || hasCalls) {
			row["content"] = ""
		}
		if assistant && deepseek {
			if alt, ok := row["reasoning"].(string); ok {
				if text(row["reasoning_content"]) == "" {
					row["reasoning_content"] = alt
				}
				delete(row, "reasoning")
			}
			if row["reasoning_content"] == nil && hasTools {
				row["reasoning_content"] = ""
			}
		}
	}
	return out
}

func requestBody(req chatRequest, a account, m model, tenant string) ([]byte, error) {
	request, err := randomUUID()
	if err != nil {
		return nil, err
	}
	session, err := randomUUID()
	if err != nil {
		return nil, err
	}
	record := request
	if req.Session != "" {
		id := sha256.Sum256([]byte(tenant + "\x00" + req.Session))
		id[6], id[8] = id[6]&15|64, id[8]&63|128
		record = fmt.Sprintf("%x-%x-%x-%x-%x", id[:4], id[4:6], id[6:8], id[8:10], id[10:16])
	}
	prompt := ""
	for i := len(req.Messages) - 1; i >= 0; i-- {
		if req.Messages[i]["role"] == "user" {
			prompt = asText(req.Messages[i]["content"])
			break
		}
	}
	label := []rune(prompt)
	if len(label) > 30 {
		label = label[:30]
	}
	if len(label) == 0 {
		label = []rune("chat")
	}
	modelConfig := object{
		"key": m.Key, "display_name": m.Name, "model": "", "format": "openai", "source": "system",
		"is_vl": m.Vision, "is_reasoning": m.Reasoning,
		"api_key": "", "url": "",
	}
	if m.InputTokens > 0 {
		modelConfig["max_input_tokens"] = m.InputTokens
	}
	params := object{}
	for key, value := range req.Params {
		params[key] = value
	}
	promptPart := object{"type": "text", "text": prompt}
	body := object{
		"version": "3", "source": 1, "task_id": "common", "agent_id": "agent_common",
		"session_type": "app", "request_id": request, "request_set_id": request, "chat_record_id": record,
		"session_id": session, "stream": true, "chat_task": "FREE_INPUT", "chat_prompt": "",
		"is_reply": true, "is_retry": false, "code_language": "", "aliyun_user_type": a.UserType,
		"messages": replayMessages(req.Messages, m, len(req.Tools) > 0), "tools": append([]object{}, req.Tools...), "parameters": params,
		"model_config": modelConfig, "chat_context": object{
			"chatPrompt": "", "features": []any{}, "imageUrls": nil, "text": promptPart,
			"extra": object{"context": []any{}, "modelConfig": modelConfig, "originalContent": promptPart},
		},
		"business": object{"product": "app", "version": clientProtocol, "type": "agent",
			"id": record, "name": string(label), "begin_at": time.Now().UnixMilli(), "stage": "start", "model_key": m.Key},
	}
	return compactJSON(body)
}

func countInput(req chatRequest) int {
	raw, _ := compactJSON(object{"messages": req.Messages, "tools": req.Tools})
	return max(1, (utf8.RuneCount(raw)+3)/4)
}
