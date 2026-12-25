package proxy

import (
	"bytes"
	"encoding/json"
	"net/http"
	"testing"
	"testing/synctest"
	"time"
)

func TestPlanQuotaEvents(t *testing.T) {
	q := PlanQuota{Status: "unknown"}
	h := make(http.Header)
	h.Set("X-Codex-Primary-Used-Percent", "12.5")
	h.Set("X-Codex-Primary-Window-Minutes", "300")
	h.Set("X-Codex-Primary-Reset-At", "2000000000")
	h.Set("X-Codex-Secondary-Used-Percent", "NaN")
	h.Set("X-Codex-Credits-Balance", "0")
	q.headers(&http.Response{Header: h, StatusCode: 200})
	if q.Primary == nil || *q.Primary.Used != 12.5 || q.Primary.Minutes != 300 || q.Primary.ResetAt != 2000000000 || q.Secondary != nil || q.Balance == nil || *q.Balance != 0 {
		t.Fatal("quota headers")
	}
	m := &measurement{quota: &q}
	event := []byte("data: " + `{"type":"codex.rate_limits","rate_limits":{"secondary":{"used_percent":24,"window_minutes":10080}},"credits":{"balance":"3.4"}}` + "\n\n")
	if len(rewriteEvent(event, "linked", m, &originRecorder{})) != 0 || q.Secondary == nil || *q.Secondary.Used != 24 || q.Primary == nil || *q.Balance != 3.4 {
		t.Fatal("streaming quota event missing or leaked to primary")
	}
	q.observe([]byte(`{"type":"codex.rate_limits","metered_limit_name":"other","rate_limits":{"primary":{"used_percent":85}}}`))
	if *q.Primary.Used != 12.5 {
		t.Fatal("incorrectly mixed another meter")
	}
	m.observe([]byte(`{"type":"response.failed","response":{"error":{"code":"subscription_sharing_usage_limit_exceeded"}}}`), true)
	if !m.failed || q.Status != "limited" {
		t.Fatal("streaming failure not recognized")
	}
	var other PlanQuota
	other.headers(&http.Response{StatusCode: 429, Header: http.Header{"X-Ratelimit-Remaining-Tokens": {"0"}}})
	if other.Status != "throttled" || other.Balance != nil || other.Primary != nil {
		t.Fatal("generic rate limit interpreted as subscription balance")
	}
	other.observe([]byte(`{"type":"error","code":"subscription_sharing_usage_unavailable"}`))
	if other.Status != "unavailable" {
		t.Fatal("usage service unavailable")
	}
}

func TestLinkedTimingMilestones(t *testing.T) {
	for _, transport := range []string{"WebSocket", "SSE"} {
		t.Run(transport, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				timing := &PlanTiming{AuthMS: 2100, HandshakeMS: 500, PrepareMS: 12}
				m := &measurement{start: time.Now(), quota: &PlanQuota{Timing: timing}}
				emit := func(data string) {
					if transport == "WebSocket" {
						m.observe([]byte(data), true)
					} else {
						rewriteEvent([]byte("data: "+data+"\n\n"), "linked", m, &originRecorder{})
					}
				}
				emit(`{"type":"codex.rate_limits"}`)
				time.Sleep(150 * time.Millisecond)
				emit(`{"type":"response.created"}`)
				emit(`{"type":"response.reasoning_summary_text.delta","delta":"private"}`)
				emit(`{"type":"response.output_text.delta","delta":""}`)
				emit(`{"type":"response.output_item.done","item":{"type":"reasoning"}}`)
				if timing.FirstEventMS == nil || *timing.FirstEventMS != 150 || timing.FirstTextMS != nil || timing.FirstToolMS != nil {
					t.Fatal("mistook metadata or reasoning for output")
				}
				time.Sleep(time.Second)
				emit(`{"type":"response.output_item.done","item":{"type":"function_call","arguments":"private"}}`)
				time.Sleep(time.Second)
				emit(`{"type":"response.output_text.delta","delta":"private"}`)
				time.Sleep(time.Second)
				emit(`{"type":"response.output_text.delta","delta":"more"}`)
				emit(`{"type":"response.output_item.done","item":{"type":"custom_tool_call"}}`)
				if timing.FirstToolMS == nil || *timing.FirstToolMS != 1150 || timing.FirstTextMS == nil || *timing.FirstTextMS != 2150 {
					t.Fatal("timings must start at send and keep the first event of each kind")
				}
				if raw, err := json.Marshal(m.quota); err != nil || bytes.Contains(raw, []byte("private")) || !bytes.Contains(raw, []byte(`"FirstTextMS":2150`)) {
					t.Fatal("unsafe or missing request timing")
				}
			})
		})
	}
}

func TestQuotaRetentionAndMeterIsolation(t *testing.T) {
	n := &Native{}
	const id = "chatgpt/mock"
	h := http.Header{}
	h.Set("X-Codex-Primary-Used-Percent", "31")
	h.Set("X-Codex-Private-Meter-Primary-Used-Percent", "60")
	h.Set("X-Codex-Credits-Balance", "0")
	q := PlanQuota{Status: "available"}
	q.headers(&http.Response{Header: h, StatusCode: 200})
	n.recordQuota(id, q)
	first, _ := n.PlanQuota(id)
	if first.Primary == nil || len(first.Additional) != 1 || *first.Additional[0].Primary.Used != 60 {
		t.Fatal("missing named meter")
	}
	next := PlanQuota{Status: "available"}
	next.observe([]byte(`{"type":"codex.rate_limits","limit_name":"codex_private_meter","rate_limits":{"secondary":{"used_percent":40}}}`))
	n.recordQuota(id, next)
	n.recordQuota(id, PlanQuota{Status: "throttled"})
	after, _ := n.PlanQuota(id)
	if after.Status != "throttled" || after.Primary == nil || *after.Primary.Used != 31 || after.Primary.ObservedAt != first.Primary.ObservedAt || after.Secondary != nil || after.Balance == nil || after.BalanceAt != first.BalanceAt {
		t.Fatal("last request erased or retimed a known snapshot")
	}
	if len(after.Additional) != 1 || *after.Additional[0].Primary.Used != 60 || *after.Additional[0].Secondary.Used != 40 || first.Additional[0].Secondary != nil {
		t.Fatal("mixed or mutated a named meter")
	}
	if b, _ := json.Marshal(after); bytes.Contains(b, []byte("private")) {
		t.Fatal("meter identifier exposed")
	}
	n.ForgetPlanQuota(id)
	if _, ok := n.PlanQuota(id); ok {
		t.Fatal("stale quota after removal")
	}
}

func TestQuotaOutOfOrderCompletion(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		n := &Native{}
		const id = "chatgpt/mock"
		slow := PlanQuota{Status: "limited"}
		h := make(http.Header)
		h.Set("X-Codex-Primary-Used-Percent", "20")
		h.Set("X-Codex-Secondary-Used-Percent", "30")
		h.Set("X-Extra-Primary-Used-Percent", "40")
		h.Set("X-Codex-Credits-Balance", "5")
		start := time.Now()
		slow.headers(&http.Response{Header: h, StatusCode: 200})
		time.Sleep(time.Second)
		fast := PlanQuota{Status: "available"}
		later := time.Now()
		fast.observe([]byte(`{"type":"codex.rate_limits","rate_limits":{"primary":{"used_percent":70}},"credits":{"balance":"0"}}`))
		fast.observe([]byte(`{"type":"codex.rate_limits","limit_name":"extra","rate_limits":{"primary":{"used_percent":60}}}`))
		time.Sleep(time.Second)
		n.recordQuota(id, fast)
		time.Sleep(time.Second)
		n.recordQuota(id, slow)
		q, ok := n.PlanQuota(id)
		if !ok || q.Status != "limited" || !q.At.Equal(time.Now()) {
			t.Fatal("lost last completion status")
		}
		if q.Primary == nil || *q.Primary.Used != 70 || !q.Primary.ObservedAt.Equal(later) || q.Balance == nil || *q.Balance != 0 || !q.BalanceAt.Equal(later) {
			t.Fatal("late completion replaced or retimed a newer observation")
		}
		if q.Secondary == nil || *q.Secondary.Used != 30 || !q.Secondary.ObservedAt.Equal(start) || len(q.Additional) != 1 || *q.Additional[0].Primary.Used != 60 || !q.Additional[0].Primary.ObservedAt.Equal(later) {
			t.Fatal("independent window or named meter was lost")
		}
	})
}
