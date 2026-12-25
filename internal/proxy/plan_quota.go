package proxy

import (
	"bytes"
	"encoding/json"
	"math"
	"net/http"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

// PlanQuota separates the latest request status from the last observed limits.
// Never infer plan allowance from token counts or ordinary HTTP rate limits.
type PlanQuota struct {
	At                 time.Time
	StartedAt          time.Time `json:",omitzero"`
	Model              string
	Transport          string      `json:",omitempty"`
	Timing             *PlanTiming `json:",omitempty"`
	Status             string
	Primary, Secondary *QuotaWindow
	Balance            *float64
	BalanceAt          time.Time    `json:",omitzero"`
	Additional         []QuotaGroup `json:",omitempty"`
}

// Only the most recent linked request is kept in memory. Setup can precede
// the first create (even by minutes), so never add it to the stream time.
type PlanTiming struct {
	AuthMS, HandshakeMS, PrepareMS          int64
	Reused, Incremental                     bool
	BodyBytes                               int64
	InputTokens, CachedTokens, OutputTokens *int64 `json:",omitempty"`
	FirstEventMS, FirstTextMS, FirstToolMS  *int64 `json:",omitempty"`
	TotalMS                                 int64
}

// Look only for milestones we haven't already seen. In particular, avoid
// unmarshaling every streamed text or reasoning delta for timing.
func (m *measurement) needsTiming(data []byte) bool {
	if m.quota == nil || m.quota.Timing == nil {
		return false
	}
	t := m.quota.Timing
	return t.FirstEventMS == nil ||
		t.FirstTextMS == nil && bytes.Contains(data, []byte("response.output_text.delta")) ||
		t.FirstToolMS == nil && bytes.Contains(data, []byte("response.output_item.done"))
}

func (m *measurement) timeEvent(data []byte) {
	ms := time.Since(m.start).Milliseconds()
	var e struct {
		Type  string
		Delta json.RawMessage
		Item  struct{ Type string }
	}
	if json.Unmarshal(data, &e) != nil || !strings.HasPrefix(e.Type, "response.") && e.Type != "error" {
		return
	}
	t := m.quota.Timing
	if t.FirstEventMS == nil {
		t.FirstEventMS = &ms
	}
	switch e.Type {
	case "response.output_text.delta":
		if t.FirstTextMS == nil && len(e.Delta) > 2 && e.Delta[0] == '"' {
			t.FirstTextMS = &ms
		}
	case "response.output_item.done":
		switch e.Item.Type {
		case "function_call", "custom_tool_call", "tool_search_call", "local_shell_call":
			if t.FirstToolMS == nil {
				t.FirstToolMS = &ms
			}
		}
	}
}

// Keep the upstream identifier private. A separate meter is never the
// default plan allowance, even if it is the only window in a response.
type QuotaGroup struct {
	id                 string
	Primary, Secondary *QuotaWindow
}

type QuotaWindow struct {
	Used       *float64  `json:"used_percent"`
	Minutes    int64     `json:"window_minutes"`
	ResetAt    int64     `json:"reset_at"`
	ObservedAt time.Time `json:"observed_at,omitzero"`
}

func (w *QuotaWindow) valid() *QuotaWindow {
	if w == nil || w.Used == nil || math.IsNaN(*w.Used) || *w.Used < 0 || *w.Used > 100 || w.Minutes < 0 || w.ResetAt < 0 || w.ResetAt > 253402300799 || (*w.Used == 0 && w.Minutes == 0 && w.ResetAt == 0) {
		return nil
	}
	return w
}

func quotaNumber(s string) *float64 {
	v, err := strconv.ParseFloat(strings.TrimSpace(s), 64)
	if err != nil || v < 0 || math.IsNaN(v) || math.IsInf(v, 0) {
		return nil
	}
	return &v
}

func headerWindow(h http.Header, prefix string, at time.Time) *QuotaWindow {
	minutes, _ := strconv.ParseInt(h.Get(prefix+"-window-minutes"), 10, 32)
	reset, _ := strconv.ParseInt(h.Get(prefix+"-reset-at"), 10, 64)
	return (&QuotaWindow{Used: quotaNumber(h.Get(prefix + "-used-percent")), Minutes: minutes, ResetAt: reset, ObservedAt: at}).valid()
}

// AddWindows validates a pair of windows from an official account query.
func (q *PlanQuota) AddWindows(id string, primary, secondary *QuotaWindow) {
	q.windows(id, primary.valid(), secondary.valid())
}

func (q *PlanQuota) windows(id string, primary, secondary *QuotaWindow) {
	if primary == nil && secondary == nil {
		return
	}
	p, s := &q.Primary, &q.Secondary
	id = strings.ReplaceAll(strings.ToLower(strings.TrimSpace(id)), "-", "_")
	if id != "" && id != "codex" {
		if len(id) > 96 {
			return
		}
		i := 0
		for i < len(q.Additional) && q.Additional[i].id != id {
			i++
		}
		if i == len(q.Additional) {
			if i >= 8 {
				return
			}
			q.Additional = append(q.Additional, QuotaGroup{id: id})
		}
		p, s = &q.Additional[i].Primary, &q.Additional[i].Secondary
	}
	if primary != nil {
		*p = primary
	}
	if secondary != nil {
		*s = secondary
	}
}

func (q *PlanQuota) headers(res *http.Response) {
	at := time.Now()
	q.windows("codex", headerWindow(res.Header, "X-Codex-Primary", at), headerWindow(res.Header, "X-Codex-Secondary", at))
	if v := quotaNumber(res.Header.Get("X-Codex-Credits-Balance")); v != nil {
		q.Balance, q.BalanceAt = v, at
	}
	// Codex may send several X-<meter>-Primary-Used-Percent families.
	var meters []string
	for name := range res.Header {
		name = strings.ToLower(name)
		if !strings.HasPrefix(name, "x-") {
			continue
		}
		for _, suffix := range []string{"-primary-used-percent", "-secondary-used-percent"} {
			if id, ok := strings.CutSuffix(name[2:], suffix); ok && strings.TrimSpace(id) != "" && id != "codex" {
				meters = append(meters, id)
				break
			}
		}
	}
	sort.Strings(meters)
	for i, id := range meters {
		if i > 0 && id == meters[i-1] {
			continue
		}
		q.windows(id, headerWindow(res.Header, "X-"+id+"-Primary", at), headerWindow(res.Header, "X-"+id+"-Secondary", at))
	}
	switch res.StatusCode {
	case 401:
		q.Status = "auth"
	case 403:
		q.Status = "forbidden"
	case 429:
		q.Status = "throttled"
	case 503:
		q.Status = "unavailable"
	}
}

// A linked account's usage belongs in its admin row. Do not let a native
// client attribute that account's usage event to its primary login.
func linkedQuotaFrame(data []byte) bool {
	if !bytes.Contains(data, []byte("codex.rate_limits")) {
		return false
	}
	var event struct{ Type string }
	return json.Unmarshal(data, &event) == nil && event.Type == "codex.rate_limits"
}

func (m *measurement) hasQuotaFrame(data []byte) bool {
	return m.quota != nil && bytes.Contains(data, []byte("codex.rate_limits"))
}

// Only fixed status values and numeric snapshots can reach the admin API.
// In particular a generic 429 does not establish that the plan is exhausted.
func (q *PlanQuota) observe(data []byte) {
	var e struct {
		Type, Code, Status string
		Error              struct{ Code string }
		Response           struct{ Error struct{ Code string } }
		Limits             struct{ Primary, Secondary *QuotaWindow } `json:"rate_limits"`
		Credits            struct{ Balance string }
		Meter              string `json:"metered_limit_name"`
		LimitName          string `json:"limit_name"`
	}
	if json.Unmarshal(data, &e) != nil {
		return
	}
	if e.Type == "codex.rate_limits" {
		at := time.Now()
		if e.Meter == "" {
			e.Meter = e.LimitName
		}
		if e.Limits.Primary != nil {
			e.Limits.Primary.ObservedAt = at
		}
		if e.Limits.Secondary != nil {
			e.Limits.Secondary.ObservedAt = at
		}
		q.windows(e.Meter, e.Limits.Primary.valid(), e.Limits.Secondary.valid())
		if v := quotaNumber(e.Credits.Balance); v != nil {
			q.Balance, q.BalanceAt = v, at
		}
		return
	}
	for _, code := range []string{e.Response.Error.Code, e.Error.Code, e.Code} {
		switch code {
		case "usage_limit_reached", "usage_limit_exceeded", "subscription_sharing_usage_limit_exceeded":
			q.Status = "limited"
			return
		case "subscription_sharing_usage_unavailable":
			q.Status = "unavailable"
			return
		case "subscription_sharing_user_not_eligible":
			q.Status = "ineligible"
			return
		case "rate_limit_exceeded":
			q.Status = "throttled"
			return
		}
	}
	if q.Status == "unknown" && (e.Type == "response.completed" || e.Status == "completed") {
		q.Status = "available"
	}
}

type quotaBook struct {
	mu   sync.Mutex
	last map[string]PlanQuota
}

func (n *Native) PlanQuota(id string) (PlanQuota, bool) {
	n.quotas.mu.Lock()
	defer n.quotas.mu.Unlock()
	q, ok := n.quotas.last[id]
	return q, ok
}
func (n *Native) ForgetPlanQuota(id string) {
	n.quotas.mu.Lock()
	defer n.quotas.mu.Unlock()
	delete(n.quotas.last, id)
}

func (n *Native) recordQuota(id string, q PlanQuota) {
	n.quotas.mu.Lock()
	defer n.quotas.mu.Unlock()
	if n.quotas.last == nil {
		n.quotas.last = make(map[string]PlanQuota)
	}
	q.At = time.Now()
	prev := n.quotas.last[id]
	// A long stream can finish after a later request. Only the status is
	// ordered by completion; merge each reading by its local receipt time.
	newest := func(current, last *QuotaWindow) *QuotaWindow {
		if current == nil || last != nil && last.ObservedAt.After(current.ObservedAt) {
			return last
		}
		return current
	}
	q.Primary = newest(q.Primary, prev.Primary)
	q.Secondary = newest(q.Secondary, prev.Secondary)
	if q.Balance == nil || prev.BalanceAt.After(q.BalanceAt) {
		q.Balance, q.BalanceAt = prev.Balance, prev.BalanceAt
	}
	for i := range q.Additional {
		g := &q.Additional[i]
		var last QuotaGroup
		for _, candidate := range prev.Additional {
			if candidate.id == g.id {
				last = candidate
				break
			}
		}
		g.Primary = newest(g.Primary, last.Primary)
		g.Secondary = newest(g.Secondary, last.Secondary)
	}
	for _, last := range prev.Additional {
		if len(q.Additional) < 8 && !slices.ContainsFunc(q.Additional, func(g QuotaGroup) bool { return g.id == last.id }) {
			q.Additional = append(q.Additional, last)
		}
	}
	n.quotas.last[id] = q
}
