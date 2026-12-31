package gateway

import (
	"bytes"
	"encoding/json"
	"io"
	"maps"
	"mime"
	"net/http"
	"time"

	"qoderhub/internal/qoder"
)

// For HTTP backends, observe small JSON responses or individual SSE data
// lines while forwarding bytes unmodified. Never hold a stream for parsing.
type usageReader struct {
	io.ReadCloser
	meter         *qoder.Meter
	sse, overflow bool
	buf           []byte
}

func observeUsage(resp *http.Response, meter *qoder.Meter) {
	kind, _, _ := mime.ParseMediaType(resp.Header.Get("Content-Type"))
	if resp.Header.Get("Content-Encoding") == "" && (kind == "application/json" || kind == "text/event-stream") {
		resp.Body = &usageReader{ReadCloser: resp.Body, meter: meter, sse: kind == "text/event-stream"}
	}
}

func (r *usageReader) Read(p []byte) (int, error) {
	n, err := r.ReadCloser.Read(p)
	for rest := p[:n]; len(rest) > 0; {
		part, more := rest, false
		rest = nil
		if r.sse {
			part, rest, more = bytes.Cut(part, []byte{'\n'})
		}
		if len(r.buf)+len(part) > 1<<20 {
			r.overflow = true
		}
		if !r.overflow {
			r.buf = append(r.buf, part...)
		}
		if more {
			r.flush()
		}
	}
	if err == io.EOF {
		r.flush()
	}
	return n, err
}

func (r *usageReader) flush() {
	raw, overflow := r.buf, r.overflow
	r.buf, r.overflow = r.buf[:0], false
	if overflow || !bytes.Contains(raw, []byte(`"usage"`)) {
		return
	}
	if r.sse {
		var found bool
		raw, found = bytes.CutPrefix(raw, []byte("data:"))
		if !found {
			return
		}
	}
	type envelope struct {
		Usage map[string]any `json:"usage"`
	}
	var event struct {
		envelope
		Response envelope `json:"response"`
		Message  envelope `json:"message"`
	}
	if json.Unmarshal(raw, &event) == nil {
		r.meter.Observe(event.Message.Usage)
		r.meter.Observe(event.Response.Usage)
		r.meter.Observe(event.Usage)
	}
}

type counters struct {
	Requests         uint64  `json:"requests"`
	Errors           uint64  `json:"errors"`
	Input            int64   `json:"input"`
	Output           int64   `json:"output"`
	Credits          float64 `json:"credits"`
	Inputs           uint64  `json:"inputs"`
	CacheReads       int64   `json:"cache_read"`
	CacheWrites      int64   `json:"cache_write"`
	Uncached         int64   `json:"uncached_input"`
	CacheReports     uint64  `json:"cache_reports"`
	Reasoning        int64   `json:"reasoning_tokens"`
	ReasoningReports uint64  `json:"reasoning_reports"`
	Outputs          uint64  `json:"outputs"`
	Charges          uint64  `json:"charges"`
}

func (c *counters) add(row requestTrace) {
	c.Requests++
	if row.Status >= 400 || row.Outcome != "http_complete" {
		c.Errors++
	}
	if n := row.Usage.Input; n != nil {
		c.Input += *n
		c.Inputs++
	}
	if u := row.Usage; u.Uncached != nil {
		c.CacheReports++
		c.Uncached += *u.Uncached
		if u.CacheRead != nil {
			c.CacheReads += *u.CacheRead
		}
		if u.CacheWrite != nil {
			c.CacheWrites += *u.CacheWrite
		}
	}
	if n := row.Usage.Reasoning; n != nil {
		c.Reasoning += *n
		c.ReasoningReports++
	}
	if n := row.Usage.Output; n != nil {
		c.Output += *n
		c.Outputs++
	}
	if n := row.Usage.Credits; n != nil {
		c.Credits += *n
		c.Charges++
	}
}

type minuteUsage struct {
	Minute int64 `json:"minute"`
	counters
}

type usageStats struct {
	counters
	ByModel   map[string]counters `json:"by_model"`
	ByKey     map[string]counters `json:"by_key"`
	ByAccount map[string]counters `json:"by_account"`
	Minutes   [60]minuteUsage     `json:"minutes"`
}

func (s *usageStats) add(row requestTrace, now time.Time) {
	s.counters.add(row)
	minute := now.Unix() / 60
	bucket := &s.Minutes[minute%60]
	if bucket.Minute != minute {
		*bucket = minuteUsage{Minute: minute}
	}
	bucket.add(row)
	if s.ByModel == nil {
		s.ByModel, s.ByKey, s.ByAccount = make(map[string]counters), make(map[string]counters), make(map[string]counters)
	}
	record := func(group map[string]counters, id string) {
		c := group[id]
		c.add(row)
		group[id] = c
	}
	record(s.ByKey, row.KeyID)
	if row.Usage.Account != "" {
		record(s.ByAccount, row.Usage.Account)
	}
	// Only use canonical names from a native catalog, never user-supplied
	// model strings, as long-lived aggregation keys.
	if row.Usage.Model != "" {
		record(s.ByModel, row.ActualRealm+"/"+row.Usage.Model)
	}
}

func (s usageStats) clone() usageStats {
	s.ByModel = maps.Clone(s.ByModel)
	s.ByKey = maps.Clone(s.ByKey)
	s.ByAccount = maps.Clone(s.ByAccount)
	return s
}
