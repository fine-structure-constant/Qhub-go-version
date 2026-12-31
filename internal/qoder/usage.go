package qoder

import (
	"math"
	"strconv"
	"sync"
)

// Usage contains only the upstream counters and the selected catalog and
// account IDs. A missing counter is different from a reported zero.
type Usage struct {
	Input       *int64   `json:"input,omitempty"`
	Uncached    *int64   `json:"uncached_input,omitempty"`
	CacheRead   *int64   `json:"cache_read,omitempty"`
	CacheWrite  *int64   `json:"cache_write,omitempty"`
	Output      *int64   `json:"output,omitempty"`
	Reasoning   *int64   `json:"reasoning_tokens,omitempty"`
	Window      int      `json:"context_window,omitempty"`
	Requested   string   `json:"requested_effort,omitempty"`
	Effort      string   `json:"sent_effort,omitempty"`
	Credits     *float64 `json:"credits,omitempty"`
	Model       string   `json:"model,omitempty"`
	Account     string   `json:"account,omitempty"`
	StreamError int      `json:"stream_error,omitempty"`
}

// The SSE producer may still be finishing when a downstream client disconnects.
type Meter struct {
	mu             sync.Mutex
	usage          Usage
	rawInput       *int64
	inclusiveInput bool
	separateCache  bool
}

func (m *Meter) setParameters(window int, requested, effort string) {
	if m == nil {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.usage.Window, m.usage.Requested, m.usage.Effort = window, requested, effort
}

func (m *Meter) selectAccount(model, account string) {
	if m == nil {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.usage.Model, m.usage.Account = model, account
}

func (m *Meter) Snapshot() Usage {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.usage
}

// An HTTP 200 can still carry an error inside a native inference event.
func (m *Meter) failStream(code int) {
	if m == nil {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.usage.StreamError = code
}

func tokenCount(values ...any) *int64 {
	var result *int64
	for _, v := range values {
		n, ok := v.(float64)
		if s, isString := v.(string); isString {
			var err error
			n, err = strconv.ParseFloat(s, 64)
			ok = err == nil
		}
		if ok && n >= 0 && n <= 1e12 && math.Trunc(n) == n {
			value := int64(n)
			result = &value
			if value > 0 {
				break
			}
		}
	}
	return result
}

// Different Qoder model families use different spellings. These are aliases,
// not independent counters. In particular, some Qwen results put the input
// cache read count in completion_tokens_details.
func details(fields object) (read, write, reasoning *int64) {
	prompt, _ := fields["prompt_tokens_details"].(object)
	input, _ := fields["input_tokens_details"].(object)
	completion, _ := fields["completion_tokens_details"].(object)
	output, _ := fields["output_tokens_details"].(object)
	read = tokenCount(prompt["cached_tokens"], input["cached_tokens"], fields["prompt_cache_hit_tokens"], fields["cached_tokens"], completion["cached_tokens"], fields["cache_read_input_tokens"])
	write = tokenCount(prompt["cache_write_tokens"], input["cache_write_tokens"], fields["cache_creation_input_tokens"])
	reasoning = tokenCount(completion["reasoning_tokens"], output["reasoning_tokens"], fields["reasoning_tokens"])
	return
}

func countValue(n *int64) int64 {
	if n == nil {
		return 0
	}
	return *n
}

// Streaming usage events are cumulative. Keep the latest value of each
// counter separately (Messages can split input and output across events).
func (m *Meter) Observe(fields map[string]any) {
	if m == nil || fields == nil {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	number := func(names ...string) *float64 {
		for _, name := range names {
			n, ok := fields[name].(float64)
			if s, isString := fields[name].(string); isString {
				var err error
				n, err = strconv.ParseFloat(s, 64)
				ok = err == nil
			}
			if ok && n >= 0 && n <= 1e12 {
				return &n
			}
		}
		return nil
	}
	if n := tokenCount(fields["prompt_tokens"], fields["input_tokens"]); n != nil {
		m.rawInput = n
	}
	if fields["prompt_tokens"] != nil || fields["input_tokens_details"] != nil {
		m.inclusiveInput = true
	}
	read, write, reasoning := details(fields)
	if read != nil {
		m.usage.CacheRead = read
	}
	if write != nil {
		m.usage.CacheWrite = write
	}
	if reasoning != nil {
		m.usage.Reasoning = reasoning
	}
	if fields["cache_read_input_tokens"] != nil || fields["cache_creation_input_tokens"] != nil {
		m.separateCache = true
	}
	if m.rawInput != nil {
		total := *m.rawInput
		cache := countValue(m.usage.CacheRead) + countValue(m.usage.CacheWrite)
		// Anthropic's input_tokens excludes both cache buckets. OpenAI's
		// prompt_tokens and Responses input_tokens already include them.
		if m.separateCache && !m.inclusiveInput {
			total += cache
		}
		m.usage.Input = &total
		m.usage.Uncached = nil
		if (m.usage.CacheRead != nil || m.separateCache) && cache <= total {
			uncached := total - cache
			m.usage.Uncached = &uncached
		}
	}
	if n := tokenCount(fields["completion_tokens"], fields["output_tokens"]); n != nil {
		m.usage.Output = n
	}
	if n := number("credits", "credit"); n != nil {
		m.usage.Credits = n
	}
}
