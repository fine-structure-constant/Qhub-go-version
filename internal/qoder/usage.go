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
	Output      *int64   `json:"output,omitempty"`
	Credits     *float64 `json:"credits,omitempty"`
	Model       string   `json:"model,omitempty"`
	Account     string   `json:"account,omitempty"`
	StreamError int      `json:"stream_error,omitempty"`
}

// The SSE producer may still be finishing when a downstream client disconnects.
type Meter struct {
	mu    sync.Mutex
	usage Usage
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
	if n := number("prompt_tokens", "input_tokens"); n != nil && math.Trunc(*n) == *n {
		value := int64(*n)
		m.usage.Input = &value
	}
	if n := number("completion_tokens", "output_tokens"); n != nil && math.Trunc(*n) == *n {
		value := int64(*n)
		m.usage.Output = &value
	}
	if n := number("credits", "credit"); n != nil {
		m.usage.Credits = n
	}
}
