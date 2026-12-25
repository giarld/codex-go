package proxy

import (
	"bufio"
	"fmt"
	"io"
	"net/http"
	"os"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestFirstEventLatency(t *testing.T) {
	if os.Getenv("CODEX_GO_MEASURE") != "1" {
		t.Skip("opt-in local measurement")
	}
	f := setup(t, func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, "data: {\"type\":\"response.created\",\"response\":{\"model\":\"target\"}}\n\n")
		w.(http.Flusher).Flush()
		fmt.Fprint(w, "data: {\"type\":\"response.completed\",\"response\":{\"model\":\"target\"}}\n\n")
	})
	direct := f.g.active.Load().cfg.Providers["a"].BaseURL + "/responses"
	input := strings.Repeat("x", 4096)
	once := func(proxy bool) time.Duration {
		path, model, key := direct, "target", "secret-a"
		if proxy {
			path = f.url + "/v1/responses"
			model = "a/alias"
			key = token
		}
		req, _ := http.NewRequest(http.MethodPost, path, strings.NewReader(`{"model":"`+model+`","stream":true,"input":"`+input+`"}`))
		req.Header.Set("Authorization", "Bearer "+key)
		req.Header.Set("Content-Type", "application/json")
		begin := latencyClock()
		resp, err := f.client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		reader := bufio.NewReader(resp.Body)
		first, err := reader.ReadString('\n')
		if err != nil || resp.StatusCode != 200 || !strings.Contains(first, model) {
			t.Fatal(first, err)
		}
		if _, err := reader.ReadString('\n'); err != nil {
			t.Fatal(err)
		}
		elapsed := latencyClock() - begin
		_, _ = io.Copy(io.Discard, reader)
		resp.Body.Close()
		return elapsed
	}
	var d, p, delta []time.Duration
	for i := range 520 {
		var a, b time.Duration
		if i%2 == 0 {
			a, b = once(false), once(true)
		} else {
			b, a = once(true), once(false)
		}
		if i >= 20 {
			d = append(d, a)
			p = append(p, b)
			delta = append(delta, b-a)
		}
	}
	for name, values := range map[string][]time.Duration{"direct": d, "proxy": p, "paired_delta": delta} {
		slices.Sort(values)
		t.Logf("%s n=%d p50=%s p95=%s p99=%s max=%s", name, len(values), values[249], values[474], values[494], values[499])
	}
}

func TestLongStream(t *testing.T) {
	if os.Getenv("CODEX_GO_MEASURE") != "1" {
		t.Skip("opt-in long stream")
	}
	f := setup(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		for range 30 {
			_, _ = io.WriteString(w, ": keepalive\n\n")
			w.(http.Flusher).Flush()
			time.Sleep(time.Second)
		}
		_, _ = io.WriteString(w, "data: {\"type\":\"response.completed\"}\n\n")
	})
	f.client.Timeout = 45 * time.Second
	b := f.do(t, f.req(`{"model":"a/alias","stream":true}`), 200)
	if strings.Count(b, ": keepalive") != 30 || !strings.Contains(b, "response.completed") {
		t.Fatal("incomplete stream")
	}
}
