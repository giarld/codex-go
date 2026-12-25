package proxy

import (
	"bytes"
	"encoding/json"
	"time"
)

type Counts struct {
	Requests     int64 `json:"requests"`
	Inflight     int64 `json:"inflight"`
	Errors       int64 `json:"errors"`
	LastMS       int64 `json:"last_ms"`
	Input        int64 `json:"input_tokens"`
	Output       int64 `json:"output_tokens"`
	Reported     int64 `json:"usage_reports"`
	Cached       int64 `json:"cached_tokens"`
	CacheInput   int64 `json:"cache_input_tokens"`
	CacheReports int64 `json:"cache_reports"`
}

func (c *Counts) add(v Counts) {
	c.Requests += v.Requests
	c.Inflight += v.Inflight
	c.Errors += v.Errors
	c.Input += v.Input
	c.Output += v.Output
	c.Reported += v.Reported
	c.Cached += v.Cached
	c.CacheInput += v.CacheInput
	c.CacheReports += v.CacheReports
}

type measurement struct {
	history         *usageHistory
	quota           *PlanQuota
	provider        string
	start           time.Time
	image           bool
	success, failed bool
	counts          Counts
}

func (h *usageHistory) begin(provider string) *measurement {
	h.mu.Lock()
	h.inflight[provider]++
	h.mu.Unlock()
	return &measurement{history: h, provider: provider, start: time.Now()}
}

func (m *measurement) finish() {
	now := time.Now()
	m.counts.Requests = 1
	m.counts.LastMS = now.Sub(m.start).Milliseconds()
	if m.failed || !m.success {
		m.counts.Errors = 1
	}
	m.history.record(now, m.provider, m.counts)
}

type tokenDetails struct {
	Cached *int64 `json:"cached_tokens"`
}

type usage struct {
	Input   *int64       `json:"input_tokens"`
	Output  *int64       `json:"output_tokens"`
	Details tokenDetails `json:"input_tokens_details"`
	// Some Responses-compatible providers use the Chat Completions names.
	Prompt        *int64       `json:"prompt_tokens"`
	Completion    *int64       `json:"completion_tokens"`
	PromptDetails tokenDetails `json:"prompt_tokens_details"`
	CacheHits     *int64       `json:"prompt_cache_hit_tokens"`
}

func (m *measurement) report(u *usage) {
	if u == nil || m.counts.Reported != 0 {
		return
	}
	in, out, cached := u.Input, u.Output, u.Details.Cached
	if in == nil && out == nil {
		in, out, cached = u.Prompt, u.Completion, u.PromptDetails.Cached
	}
	if in == nil || out == nil || *in < 0 || *out < 0 {
		return
	}
	m.counts.Input, m.counts.Output, m.counts.Reported = *in, *out, 1
	if cached == nil {
		cached = u.CacheHits
	}
	// Unknown cache usage must not dilute a known hit rate. A reported
	// zero, on the other hand, is a valid miss.
	if cached != nil && *cached >= 0 && *cached <= *in {
		m.counts.Cached, m.counts.CacheInput, m.counts.CacheReports = *cached, *in, 1
	}
}

func hasStats(data []byte) bool {
	return bytes.Contains(data, []byte(`"usage"`)) || bytes.Contains(data, []byte(".completed")) ||
		bytes.Contains(data, []byte("response.failed")) || bytes.Contains(data, []byte("response.incomplete")) ||
		bytes.Contains(data, []byte(`"error"`))
}

// observe returns whether the event ended a streaming response.
func (m *measurement) observe(data []byte, streaming bool) bool {
	if streaming && m.needsTiming(data) {
		m.timeEvent(data)
	}
	if !hasStats(data) && !m.hasQuotaFrame(data) {
		return false
	}
	if m.quota != nil {
		m.quota.observe(data)
	}
	var result struct {
		Type     string          `json:"type"`
		Error    json.RawMessage `json:"error"`
		Usage    *usage          `json:"usage"`
		Response struct {
			Usage *usage `json:"usage"`
		} `json:"response"`
	}
	if json.Unmarshal(data, &result) != nil {
		return false
	}
	if len(result.Error) > 0 && string(result.Error) != "null" {
		m.failed = true
	}
	terminal := false
	if streaming {
		switch result.Type {
		case "response.completed":
			m.success, terminal = true, true
		case "image_generation.completed", "image_edit.completed":
			// Only the dedicated Images endpoints end on an image event.
			if !m.image {
				return false
			}
			m.success, terminal = true, true
		case "response.failed", "response.incomplete", "error":
			m.failed, terminal = true, true
		case "response.created", "response.in_progress":
			return false
		}
	}
	m.report(result.Usage)
	m.report(result.Response.Usage)
	return terminal
}
