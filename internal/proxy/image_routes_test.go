package proxy

import (
	"bytes"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"codex-go/internal/integration"
)

func TestLargeImageStreamAccounting(t *testing.T) {
	payload := strings.Repeat("a", maxEvent+4)
	for _, tc := range []struct {
		kind string
		ok   bool
	}{
		{"image_generation.completed", true},
		{"image_edit.completed", true},
		{"image_generation.partial_image", false},
		{"error", false},
	} {
		t.Run(tc.kind, func(t *testing.T) {
			m := &measurement{image: true}
			rec := httptest.NewRecorder()
			w := &subscriptionWriter{ResponseWriter: rec, m: m}
			w.Header().Set("Content-Type", "text/event-stream")
			w.WriteHeader(200)
			// The completion type may come after the large payload. Split an
			// escape and the CRLF to exercise observation across write calls.
			prefix := "data: " + `{"note":"escaped \`
			suffix := `"quote","b64_json":"` + payload + `","type":"` + tc.kind + `","usage":{"input_tokens":3,"output_tokens":9}}` + "\r\n\r\n"
			want := []byte(prefix + suffix)
			w.Write(want[:len(prefix)])
			for rest := want[len(prefix):]; len(rest) != 0; {
				n := min(32<<10, len(rest))
				if n > 1 && n == len(rest) {
					n--
				}
				w.Write(rest[:n])
				rest = rest[n:]
				if len(w.buf) > 1024 {
					t.Fatal("buffered image payload")
				}
			}
			w.complete()
			if !bytes.Equal(rec.Body.Bytes(), want) || m.success != tc.ok || m.failed != (tc.kind == "error") {
				t.Fatalf("image relay status: success=%t failed=%t", m.success, m.failed)
			}
			if tc.ok && (m.counts.Reported != 1 || m.counts.Input != 3 || m.counts.Output != 9) {
				t.Fatal("missing image usage", m.counts)
			}
		})
	}
}

func TestSubscriptionImageStreams(t *testing.T) {
	const prefix = "/native/mock/v1"
	const turn = "streamed-images"
	f := setup(t, nil)
	n := NewNative(f.g)
	defer n.Close()
	n.Set(integration.Plan{Active: true, Prefix: prefix})
	n.routes.Load().rememberTurn(turn, imageOwner{})
	for _, tc := range []struct {
		path, data      string
		errors, reports int64
	}{
		{"/images/generations", `{"type":"image_generation.completed","usage":{"input_tokens":3,"output_tokens":7}}`, 0, 1},
		{"/images/edits", `{"type":"image_edit.completed","usage":{"input_tokens":5,"output_tokens":9}}`, 0, 1},
		{"/images/edits", `{"type":"image_edit.completed"}`, 0, 0},
		{"/images/generations", `{"type":"image_generation.partial_image"}`, 1, 0},
		{"/images/edits", `{"type":"error","error":{"message":"mock"}}`, 1, 0},
	} {
		before := f.g.Stats().Subscription
		event := "data: " + tc.data + "\r\n\r\n"
		n.official.Transport = roundTrip(func(*http.Request) (*http.Response, error) {
			rec := httptest.NewRecorder()
			rec.Header().Set("Content-Type", "text/event-stream")
			rec.WriteString(event)
			return rec.Result(), nil
		})
		r := httptest.NewRequest("POST", prefix+tc.path, strings.NewReader(`{"model":"gpt-image-2","stream":true}`))
		r.Host = f.g.Addr()
		r.Header.Set("Authorization", "Bearer simulated")
		r.Header.Set("X-Codex-Turn-Metadata", `{"turn_id":"`+turn+`"}`)
		r.Header.Set("X-Codex-Image-Turn-Id", turn)
		rec := httptest.NewRecorder()
		n.ServeHTTP(rec, r)
		after := f.g.Stats().Subscription
		if rec.Code != 200 || rec.Body.String() != event || after.Requests != before.Requests+1 || after.Errors != before.Errors+tc.errors || after.Reported != before.Reported+tc.reports {
			t.Fatalf("unexpected image relay or usage for %s: %+v", tc.data, after)
		}
	}
	if s := f.g.Stats().Subscription; s.Input != 8 || s.Output != 16 {
		t.Fatal("image token totals", s)
	}
	// An image event must never settle a Responses WebSocket request.
	m := &measurement{}
	if m.observe([]byte(`{"type":"image_generation.completed"}`), true) || m.success {
		t.Fatal("image event completed a Responses request")
	}
}

func TestNativeImageRoutes(t *testing.T) {
	const prefix = "/native/local/v1"
	const generate = "/images/generations"
	const edit = "/images/edits"
	const payload = `{"model":"gpt-image-2","prompt":"synthetic","future":1.00}`
	const limited = `{"error":{"message":"quota","code":"rate_limit_exceeded"}}`
	var n *Native
	var official, third atomic.Int32
	f := setup(t, func(w http.ResponseWriter, r *http.Request) {
		third.Add(1)
		if r.URL.Path != "/b/v1/responses" || r.Header.Get("Authorization") != "Bearer secret-b" || r.Header.Get("X-Codex-Turn-Metadata") != "" || r.Header.Get("ChatGPT-Account-Id") != "" {
			t.Error("unexpected request or subscription metadata sent to third party")
		}
		fmt.Fprint(w, `{"model":"target"}`)
	}, func(g *Gateway) http.Handler { n = NewNative(g); return n })
	defer n.Close()
	n.Set(integration.Plan{Active: true, Prefix: prefix, Official: []integration.Mode{{Slug: "native"}}})
	request := func(path, body, turn string) *http.Request {
		r := f.req(body)
		r.URL.Path = prefix + path
		r.Header.Set("Authorization", "Bearer mock-subscriber")
		r.Header.Set("ChatGPT-Account-ID", "mock-account")
		r.Header.Set("Cookie", "must-not-pass")
		r.Header.Set("X-Codex-Turn-Metadata", fmt.Sprintf(`{"turn_id":%q}`, turn))
		if path != "/responses" {
			r.Header.Set("X-Codex-Image-Turn-Id", turn)
		}
		return r
	}
	n.official.Transport = roundTrip(func(r *http.Request) (*http.Response, error) {
		official.Add(1)
		rec := httptest.NewRecorder()
		if r.URL.Scheme != "https" || r.Host != "chatgpt.com" || r.Header.Get("Authorization") != "Bearer mock-subscriber" || r.Header.Get("ChatGPT-Account-ID") != "mock-account" || r.Header.Get("Cookie") != "" {
			t.Error("unexpected upstream or leaked cookie")
		}
		if r.URL.Path == "/backend-api/codex/responses" {
			fmt.Fprint(rec, `{}`)
			return rec.Result(), nil
		}
		b, err := io.ReadAll(r.Body)
		if err != nil || string(b) != payload || r.Header.Get("X-Codex-Image-Turn-Id") != "first" {
			t.Error("image payload or headers changed")
		}
		switch r.URL.Path {
		case "/backend-api/codex" + generate:
			rec.Header().Set("Content-Type", "application/json")
			rec.Header().Set("Retry-After", "10")
			rec.Header().Set("Set-Cookie", "private")
			rec.Header().Set("X-Codex-Imagegen-Request-Id", "mock-id")
			rec.WriteHeader(429)
			fmt.Fprint(rec, limited)
		case "/backend-api/codex" + edit:
			rec.Header().Set("Location", f.url)
			rec.WriteHeader(307)
		default:
			t.Error("wrong endpoint")
		}
		return rec.Result(), nil
	})
	f.do(t, request(generate, payload, "first"), 403)
	f.do(t, request("/responses", `{"model":"native"}`, "first"), 200)
	f.do(t, request("/responses", `{"model":"b/alias"}`, "other"), 200)
	f.do(t, request(edit, payload, "other"), 403)
	for _, path := range []string{generate, edit} {
		f.do(t, request(path, `{"model":"b/alias"}`, "first"), 400)
		f.do(t, request(path, `{"model":"native"}`, "first"), 400)
		f.do(t, request(path, `{"model":"gpt-image-2","model":"b/alias"}`, "first"), 400)
		r := request(path, payload, "first")
		r.Header.Del("Authorization")
		f.do(t, r, 401)
		r = request(path, payload, "first")
		r.Method = http.MethodGet
		f.do(t, r, 405)
		r = request(path, payload, "first")
		r.Header.Set("X-Codex-Image-Turn-Id", "other")
		f.do(t, r, 403)
		r = request(path, payload, "first")
		r.Header.Del("X-Codex-Turn-Metadata")
		f.do(t, r, 403)
		r = request(path, payload, "first")
		r.URL.Path = "/v1" + path
		r.Header.Del("ChatGPT-Account-ID")
		r.Header.Set("Authorization", "Bearer "+token)
		f.do(t, r, 404)
	}
	f.do(t, request("/images/variations", payload, "first"), 404)
	res, err := f.client.Do(request(generate, payload, "first"))
	if err != nil {
		t.Fatal(err)
	}
	b, err := io.ReadAll(res.Body)
	res.Body.Close()
	if err != nil || res.StatusCode != 429 || string(b) != limited || res.Header.Get("Retry-After") != "10" || res.Header.Get("X-Codex-Imagegen-Request-ID") != "mock-id" || res.Header.Get("Set-Cookie") != "" {
		t.Fatal("rate limit response changed")
	}
	f.do(t, request(edit, payload, "first"), 502)
	f.do(t, request("/responses", `{"model":"b/alias"}`, "first"), 200)
	f.do(t, request(generate, payload, "first"), 403)
	if official.Load() != 3 || third.Load() != 2 {
		t.Fatal("unexpected forwarding or retry")
	}
	stats := f.g.Stats()
	if stats.Subscription.Requests != 3 || stats.Subscription.Errors != 2 || stats.ThirdParty.Requests != 2 {
		t.Fatalf("image requests must be counted only after forwarding: %+v", stats)
	}
}

func TestImageTurnExpiry(t *testing.T) {
	var c nativeRoutes
	h := http.Header{}
	h.Set("X-Codex-Image-Turn-ID", "old")
	h.Set("X-Codex-Turn-Metadata", `{"turn_id":"old"}`)
	c.rememberTurn("old", imageOwner{})
	c.imageTurns["old"].at = time.Now().Add(-3 * time.Hour)
	if _, ok := c.imageOwner(h); ok {
		t.Fatal("expired turn accepted")
	}
	for i := range 300 {
		c.rememberTurn(fmt.Sprint(i), imageOwner{})
	}
	if _, ok := c.imageTurns["old"]; ok || len(c.imageTurns) != 256 {
		t.Fatal("turn cache not bounded")
	}
}
