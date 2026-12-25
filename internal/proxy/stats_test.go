package proxy

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"codex-go/internal/integration"
)

func TestUsageAcrossRoutes(t *testing.T) {
	const prefix = "/native/mock/v1"
	const completed = `{"type":"response.completed","response":{"usage":{"input_tokens":150,"output_tokens":5,"input_tokens_details":{"cached_tokens":90}}}}`
	const sse = ": heartbeat\r\n\r\ndata: {\"type\":\"response.created\",\"response\":{\"usage\":{\"input_tokens\":0,\"output_tokens\":0}}}\r\n\r\n" +
		"data: " + completed + "\r\n\r\ndata: " + completed + "\r\n\r\ndata: [DONE]\r\n\r\n"
	f := setup(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/a/v1/responses":
			w.Header().Set("Content-Type", "text/event-stream")
			io.WriteString(w, sse)
		case "/b/v1/responses":
			fmt.Fprint(w, `{"usage":{"input_tokens":50,"output_tokens":3,"input_tokens_details":{"cached_tokens":0}}}`)
		case "/b/v1/responses/compact":
			fmt.Fprint(w, `{"usage":{"input_tokens":500,"output_tokens":22}}`)
		default:
			t.Error("unexpected third-party endpoint")
		}
	})
	n := NewNative(f.g)
	defer n.Close()
	n.Set(integration.Plan{Active: true, Prefix: prefix, Official: []integration.Mode{{Slug: "native"}}})
	n.official.Transport = roundTrip(func(r *http.Request) (*http.Response, error) {
		rec := httptest.NewRecorder()
		switch r.URL.Path {
		case "/backend-api/codex/responses":
			if r.Header.Get("Accept-Encoding") != "identity" {
				t.Error("compressed response requested")
			}
			rec.Header().Set("Content-Type", "text/event-stream; charset=utf-8")
			rec.WriteString(sse)
		case "/backend-api/codex/responses/compact":
			rec.Header().Set("Content-Type", "application/json")
			rec.WriteString(`{"usage":{"input_tokens":7,"output_tokens":4}}`)
		case "/backend-api/codex/models":
			rec.WriteString(`{"models":[]}`)
		default:
			t.Error("unexpected official endpoint")
		}
		return rec.Result(), nil
	})
	send := func(path, model string, status int) string {
		t.Helper()
		r := f.req(`{"model":"` + model + `","input":"private-input"}`)
		r.URL.Scheme, r.URL.Host = "", ""
		r.URL.Path = path
		if path == prefix+"/models" {
			r.Method = "GET"
		}
		w := httptest.NewRecorder()
		n.ServeHTTP(w, r)
		if w.Code != status {
			t.Fatalf("%s: %d %s", path, w.Code, w.Body)
		}
		return w.Body.String()
	}
	send(prefix+"/models", "", 200)
	send(prefix+"/responses", "unknown", 400)
	if body := send(prefix+"/responses", "native", 200); body != sse {
		t.Fatalf("official SSE changed: %q", body)
	}
	send(prefix+"/responses/compact", "native", 200)
	send(prefix+"/responses", "a/alias", 200)
	send("/v1/responses", "b/alias", 200)
	send("/v1/responses/compact", "b/alias", 200)

	r := f.req("")
	r.Header.Set("Authorization", "Bearer "+admin)
	r.URL.Path = "/_control/stats"
	var data Statistics
	if err := json.Unmarshal([]byte(f.do(t, r, 200)), &data); err != nil {
		t.Fatal(err)
	}
	if s := data.Subscription; s.Requests != 2 || s.Reported != 2 || s.Errors != 0 || s.Input != 157 || s.Output != 9 || s.Cached != 90 || s.CacheInput != 150 || s.CacheReports != 1 {
		t.Fatalf("subscription: %+v", s)
	}
	if s := data.ThirdParty; s.Requests != 3 || s.Reported != 3 || s.Errors != 0 || s.Input != 700 || s.Output != 30 || s.Cached != 90 || s.CacheInput != 200 || s.CacheReports != 2 {
		t.Fatalf("third party: %+v", s)
	}
	if len(data.Providers) != 2 || data.Providers["a"].Cached != 90 || data.Providers["b"].CacheInput != 50 || data.Providers["b"].Cached != 0 {
		t.Fatal(data.Providers)
	}
	if err := f.g.Reload(); err != nil {
		t.Fatal(err)
	}
	cfg := f.g.Config()
	file := cfg.File
	file.Providers = nil
	if err := f.g.Save(file, cfg.Revision); err != nil {
		t.Fatal(err)
	}
	f.g.Close()
	raw, err := os.ReadFile(f.path + ".usage.json")
	if err != nil || strings.Contains(string(raw), "private-input") || strings.Contains(string(raw), token) || strings.Contains(string(raw), "secret-") || strings.Contains(string(raw), "alias") {
		t.Fatal("missing or sensitive usage sidecar", err)
	}
	restart, err := New(f.path)
	if err != nil {
		t.Fatal(err)
	}
	defer restart.Close()
	got := restart.Stats()
	if got.Subscription != data.Subscription || got.ThirdParty != data.ThirdParty || got.Providers["b"] != data.Providers["b"] || got.StorageError {
		t.Fatalf("lost history after reload/save/restart: %+v", got)
	}
}

func TestSubscriptionSSEChunks(t *testing.T) {
	const event = "event: response.completed\r\ndata: {\"type\":\"response.completed\",\r\ndata: \"response\":{\"usage\":{\"input_tokens\":4,\"output_tokens\":1}}}\r\n\r\n"
	m := &measurement{}
	rec := httptest.NewRecorder()
	w := &subscriptionWriter{ResponseWriter: rec, m: m}
	w.Header().Set("Content-Type", "text/event-stream")
	w.WriteHeader(200)
	oversize := "data: " + strings.Repeat("x", maxEvent) + "\n\n"
	io.WriteString(w, oversize)
	for i := range len(event) {
		io.WriteString(w, event[i:i+1])
		if rec.Body.Len() != len(oversize)+i+1 {
			t.Fatal("official stream buffered or truncated")
		}
	}
	w.complete()
	if !m.success || m.failed || m.counts.Input != 4 || m.counts.Reported != 1 || m.counts.CacheReports != 0 {
		t.Fatalf("failed to resume observation: %+v", m)
	}
}

func TestUsageRetention(t *testing.T) {
	f := setup(t, nil)
	h := f.g.active.Load().history
	now := time.Now().Truncate(time.Minute)
	old := now.Add(-retention).Unix() / 60
	h.mu.Lock()
	h.data = usageFile{Since: now.Add(-100 * time.Hour), Minutes: map[int64]map[string]Counts{
		old - 1:         {"a": {Requests: 4, Input: 9999}},
		old:             {subscription: {Requests: 3}},
		old + 5:         {subscription: {Requests: 1, Input: 30}, "a": {Requests: 1, LastMS: 10}},
		now.Unix() / 60: {"a": {Requests: 2, LastMS: 20}},
	}}
	h.mu.Unlock()
	pending := h.begin("a")
	s := f.g.Stats()
	if s.Since.Before(now.Add(-retention)) || s.Subscription.Requests != 1 || s.ThirdParty.Requests != 4 || s.ThirdParty.Inflight != 1 || s.ThirdParty.Input != 0 || s.Providers["a"].LastMS != 20 {
		t.Fatalf("invalid 72-hour window: %+v", s)
	}
	f.g.Close()
	raw, err := os.ReadFile(f.path + ".usage.json")
	var disk usageFile
	if err != nil || json.Unmarshal(raw, &disk) != nil || len(disk.Minutes) != 2 || disk.Minutes[old] != nil || disk.Minutes[old-1] != nil {
		t.Fatalf("expired data retained: %v", err)
	}
	restarted, err := New(f.path)
	if err != nil {
		t.Fatal(err)
	}
	defer restarted.Close()
	if s := restarted.Stats(); s.ThirdParty.Inflight != 0 || s.ThirdParty.Requests != 3 {
		t.Fatalf("persisted in-flight requests: %+v", s)
	}
	pending.finish()
}

func TestUsageFileLimits(t *testing.T) {
	path := filepath.Join(t.TempDir(), "usage.json")
	data := usageFile{Since: time.Now(), Minutes: map[int64]map[string]Counts{1: {"a": {Requests: 1}}}}
	if err := data.save(path, maxUsageFile); err != nil {
		t.Fatal(err)
	}
	original, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	limit := int64(len(original))
	var restored usageFile
	if err := restored.decode(bytes.NewReader(original), limit); err != nil {
		t.Fatal("rejected exact-size snapshot", err)
	}
	if err := restored.save(path, limit); err != nil {
		t.Fatal("failed to rewrite exact-size snapshot", err)
	}
	// Even a complete JSON value followed by excess whitespace is oversized.
	var oversized usageFile
	if err := oversized.decode(bytes.NewReader(append(bytes.Clone(original), ' ')), limit); !errors.Is(err, errUsageSize) {
		t.Fatal("excess bytes accepted on read", err)
	}
	data.Minutes[2] = map[string]Counts{"b": {Requests: 2}}
	if err := data.save(path, limit); !errors.Is(err, errUsageSize) {
		t.Fatal("oversized write should fail", err)
	}
	if b, err := os.ReadFile(path); err != nil || !bytes.Equal(original, b) {
		t.Fatal("oversized write replaced the previous snapshot", err)
	}
}

func TestUsageOverlappingWriters(t *testing.T) {
	for _, order := range []string{"old-first", "new-first", "concurrent"} {
		t.Run(order, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "usage.json")
			record := func(h *usageHistory, id string, tokens int64) {
				m := h.begin(id)
				m.success = true
				m.counts = Counts{Input: tokens, Reported: 1}
				m.finish()
			}
			seed := newHistory(path)
			record(seed, "a", 10)
			seed.close()
			old, next := newHistory(path), newHistory(path)
			record(old, "a", 2)
			record(old, subscription, 7)
			record(next, "a", 3)
			record(next, "chatgpt/b", 5)
			switch order {
			case "old-first":
				old.close()
				next.close()
			case "new-first":
				next.close()
				old.close()
			case "concurrent":
				var wg sync.WaitGroup
				wg.Go(old.close)
				wg.Go(next.close)
				wg.Wait()
			}
			check := newHistory(path)
			check.close()
			got := map[string]Counts{}
			for _, bucket := range check.data.Minutes {
				for id, c := range bucket {
					sum := got[id]
					sum.add(c)
					got[id] = sum
				}
			}
			if seed.storageError || old.storageError || next.storageError || check.storageError ||
				got["a"].Requests != 3 || got["a"].Input != 15 || got[subscription].Input != 7 || got["chatgpt/b"].Input != 5 {
				t.Fatalf("lost or double-counted requests across writers: %+v", got)
			}
		})
	}
}

func TestUsageProtectsUnreadableReplacement(t *testing.T) {
	path := filepath.Join(t.TempDir(), "usage.json")
	h := newHistory(path)
	h.begin("a").finish()
	if err := os.WriteFile(path, []byte("broken"), 0600); err != nil {
		t.Fatal(err)
	}
	h.close()
	if data, err := os.ReadFile(path); err != nil || string(data) != "broken" || !h.storageError {
		t.Fatalf("overwrote an unreadable replacement: %v", err)
	}
}

func TestUsageSyncWhileIdle(t *testing.T) {
	path := filepath.Join(t.TempDir(), "usage.json")
	// Drive the writer ticks explicitly instead of sleeping between updates.
	old, next := loadHistory(path), loadHistory(path)
	record := func(h *usageHistory) {
		m := h.begin("a")
		m.success = true
		m.finish()
		h.flush(true)
		if h.storageError {
			t.Fatal("write failed")
		}
	}
	record(old)
	record(next)
	record(old)
	next.flush(true)
	if next.storageError || next.dirty || len(next.pending) != 0 {
		t.Fatal("idle refresh failed or introduced pending writes")
	}
	var requests int64
	for _, bucket := range next.data.Minutes {
		requests += bucket["a"].Requests
	}
	if requests != 3 {
		t.Fatalf("idle listener sees %d requests, want 3", requests)
	}
	record(next)
	check := loadHistory(path)
	requests = 0
	for _, bucket := range check.data.Minutes {
		requests += bucket["a"].Requests
	}
	if requests != 4 {
		t.Fatalf("saved %d requests after idle refresh, want 4", requests)
	}
}

func TestUsageLargeHistory(t *testing.T) {
	f := setup(t, nil)
	h := f.g.active.Load().history
	// Leave room for a minute rollover while exercising the old 32 MiB limit.
	const minutes, sources = 4200, 46
	bucket := make(map[string]Counts, sources)
	for i := range sources {
		bucket[fmt.Sprintf("supplier%d", i)] = Counts{Requests: 1, Input: 5000, Output: 22, Reported: 1}
	}
	now := time.Now().Unix() / 60
	h.mu.Lock()
	for i := range int64(minutes) {
		h.data.Minutes[now-i] = bucket
	}
	h.dirty = true
	h.mu.Unlock()
	f.g.Close()
	info, err := os.Stat(h.path)
	if err != nil || info.Size() <= 32<<20 {
		t.Fatal("fixture did not exceed the previous read limit", err)
	}
	for i := range 2 {
		g, err := New(f.path)
		if err != nil {
			t.Fatal(err)
		}
		s := g.Stats()
		if i == 0 {
			m := g.active.Load().history.begin("a")
			m.success = true
			m.finish()
		}
		g.Close()
		if s.StorageError || s.ThirdParty.Requests != int64(minutes*sources+i) || s.ThirdParty.Input != minutes*sources*5000 {
			t.Fatalf("restart %d lost usage: %+v", i, s.ThirdParty)
		}
	}
}

func TestUsageChart(t *testing.T) {
	f := setup(t, nil)
	h := f.g.active.Load().history
	minute := time.Now().Unix() / 60
	h.mu.Lock()
	h.data.Minutes = map[int64]map[string]Counts{
		minute - 3: {
			subscription: {Requests: 2, Input: 40, Output: 5, Reported: 2},
			"a":          {Requests: 1, Input: 10, Output: 3, Cached: 5, CacheInput: 10, Reported: 1, CacheReports: 1},
			"b":          {Requests: 4, Input: 100, Output: 9, Reported: 4},
		},
		minute - 1:    {"a": {Requests: 1, Input: 90, Output: 9, CacheInput: 90, Reported: 1, CacheReports: 1}},
		minute - 90:   {"a": {Requests: 7, Errors: 2}},
		minute - 1500: {"subscription": {Requests: 15}},
		minute - 4320: {"expired": {Requests: 100}},
	}
	h.mu.Unlock()
	pending := h.begin("b")
	defer pending.finish()
	for _, tc := range []struct {
		hours, step, size int
		requests          int64
	}{{1, 5, 12, 7}, {24, 30, 48, 14}, {72, 60, 72, 29}} {
		r, err := f.g.Usage(tc.hours)
		if err != nil || r.StepMinutes != tc.step || len(r.Points) != tc.size {
			t.Fatalf("invalid series %d h: %v", tc.hours, err)
		}
		last := r.Points[tc.size-1]
		if last[subscription].Requests != 2 || last["b"].Requests != 4 || last["a"].Requests != 2 || r.Providers["b"].Inflight != 1 {
			t.Fatalf("unexpected sources or in-flight requests in trend: %+v", last)
		}
		if c := last["a"]; c.Cached != 5 || c.CacheInput != 100 || c.Input != 100 || c.Output != 12 || c.CacheReports != 2 {
			t.Fatalf("incorrect cache weighting: %+v", c)
		}
		var sum int64
		for _, p := range r.Points {
			for id, v := range p {
				if id != subscription {
					sum += v.Requests
				}
			}
		}
		if sum+1 != tc.requests || r.ThirdParty.Requests != tc.requests || r.Subscription.Requests != 2 {
			t.Fatalf("%dh: chart=%d totals=%+v", tc.hours, sum, r.Statistics)
		}
	}
	if _, err := f.g.Usage(73); err == nil {
		t.Error("accepted unsupported chart range")
	}
	if s := f.g.Stats(); s.ThirdParty.Requests != 29 || s.Providers["subscription"].Requests != 15 || s.Subscription.Requests != 2 {
		t.Fatal("shorter ranges changed 72-hour totals")
	}
}

func TestUsageParsing(t *testing.T) {
	for _, tc := range []struct {
		usage                      string
		reported, cached, eligible int64
	}{
		{`{}`, 0, 0, 0},
		{`{"input_tokens":12,"output_tokens":-1}`, 0, 0, 0},
		{`{"input_tokens":12,"output_tokens":2,"input_tokens_details":{"cached_tokens":null}}`, 1, 0, 0},
		{`{"input_tokens":12,"output_tokens":2,"input_tokens_details":{"cached_tokens":15}}`, 1, 0, 0},
		{`{"input_tokens":12,"output_tokens":2,"input_tokens_details":{"cached_tokens":0}}`, 1, 0, 12},
		{`{"prompt_tokens":12,"completion_tokens":2,"prompt_tokens_details":{"cached_tokens":9}}`, 1, 9, 12},
		{`{"prompt_tokens":12,"completion_tokens":2,"prompt_cache_hit_tokens":8}`, 1, 8, 12},
	} {
		m := &measurement{}
		m.observe([]byte(`{"usage":`+tc.usage+`}`), false)
		if c := m.counts; c.Reported != tc.reported || c.Cached != tc.cached || c.CacheInput != tc.eligible {
			t.Errorf("%s: %+v", tc.usage, c)
		}
	}
}

func TestReadOnlyHistoryPrunesWhileIdle(t *testing.T) {
	path := filepath.Join(t.TempDir(), "usage.json")
	const damaged = `{"minutes":`
	if err := os.WriteFile(path, []byte(damaged), 0600); err != nil {
		t.Fatal(err)
	}
	h := loadHistory(path)
	now := time.Now()
	for _, at := range []time.Time{now.Add(-retention - time.Hour), now} {
		h.inflight["p"]++
		h.record(at, "p", Counts{Requests: 1})
	}
	h.flush(true) // No call to Stats or Usage to trigger pruning.
	if !h.storageError || len(h.data.Minutes) != 1 || h.data.Minutes[now.Unix()/60]["p"].Requests != 1 {
		t.Fatalf("unexpected read-only history: %+v", h.data.Minutes)
	}
	if b, err := os.ReadFile(path); err != nil || string(b) != damaged {
		t.Fatal("unreadable original was overwritten", err)
	}
}

func TestUsageStorageFailure(t *testing.T) {
	f := setup(t, nil)
	f.g.Close()
	path := f.path + ".usage.json"
	const damaged = `{"minutes":`
	if err := os.WriteFile(path, []byte(damaged), 0600); err != nil {
		t.Fatal(err)
	}
	g, err := New(f.path)
	if err != nil {
		t.Fatal(err)
	}
	g.active.Load().history.begin("a").finish()
	g.Close()
	if s := g.Stats(); !s.StorageError || s.ThirdParty.Requests != 1 {
		t.Fatal("missing warning or in-memory totals for corrupt usage file")
	}
	if b, err := os.ReadFile(path); err != nil || string(b) != damaged {
		t.Fatal("unreadable original was overwritten", err)
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	g, err = New(f.path)
	if err != nil {
		t.Fatal(err)
	}
	defer g.Close()
	if err := os.Mkdir(path, 0700); err != nil {
		t.Fatal(err)
	}
	socket := socketUsage{history: g.active.Load().history}
	socket.begin(true)
	socket.observe([]byte(`{"type":"response.completed"}`))
	socket.begin(false)
	socket.observe([]byte(`{"type":"response.failed","response":{"usage":{"input_tokens":5,"output_tokens":0}}}`))
	socket.begin(false)
	socket.close()
	g.Close()
	s := g.Stats()
	if !s.StorageError || s.Subscription.Requests != 2 || s.Subscription.Inflight != 0 || s.Subscription.Errors != 2 || s.Subscription.Input != 5 {
		t.Fatalf("failed to preserve in-memory counts on write failure: %+v", s)
	}
}
