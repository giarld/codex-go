package proxy

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"codex-go/internal/integration"
	"github.com/coder/websocket"
)

func TestNativeWebSocket(t *testing.T) {
	const prefix = "/native/mock/v1"
	var n *Native
	f := setup(t, func(http.ResponseWriter, *http.Request) { t.Error("unexpected third party call") }, func(g *Gateway) http.Handler { n = NewNative(g); return n })
	defer n.Close()
	n.Set(integration.Plan{Active: true, Prefix: prefix, Official: []integration.Mode{{Slug: "native"}}})
	ctx, cancel := context.WithTimeout(t.Context(), 45*time.Second)
	defer cancel()
	const event = `{"type":"response.reasoning_summary_text.delta","delta":"progress"}`
	const completed = `{"type":"response.completed","response":{"usage":{"input_tokens":32,"output_tokens":4,"input_tokens_details":{"cached_tokens":8}}}}`
	var calls, frames atomic.Int32
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Codex-Turn-State") == "redirect" {
			w.Header().Set("Location", "https://example.invalid/")
			w.WriteHeader(307)
			return
		}
		w.Header().Set("X-Codex-Turn-State", "state")
		w.Header().Set("Set-Cookie", "private=1")
		c, err := websocket.Accept(w, r, nil)
		if err != nil {
			t.Error(err)
			return
		}
		defer c.CloseNow()
		c.SetReadLimit(-1)
		for {
			kind, src, err := c.Reader(ctx)
			if err != nil || kind != websocket.MessageText {
				return
			}
			frames.Add(1)
			h := sha256.New()
			if _, err := io.Copy(h, src); err != nil {
				return
			}
			if c.Write(ctx, websocket.MessageBinary, h.Sum(nil)) != nil || c.Write(ctx, kind, []byte(event)) != nil || c.Write(ctx, kind, []byte(completed)) != nil {
				return
			}
		}
	}))
	defer up.Close()
	n.official.Transport = roundTrip(func(r *http.Request) (*http.Response, error) {
		calls.Add(1)
		if r.URL.String() != "https://chatgpt.com/backend-api/codex/responses" || r.Header.Get("Authorization") != "Bearer synthetic" || r.Header.Get("Cookie") != "" || r.Header.Get("X-Api-Key") != "" || r.Header.Get("OpenAI-Beta") != "beta" {
			t.Error("invalid upstream handshake")
		}
		switch r.Header.Get("X-Codex-Turn-State") {
		case "disconnect":
			return nil, io.ErrUnexpectedEOF
		case "timeout":
			return nil, context.DeadlineExceeded
		case "408", "429", "502", "503", "403", "426":
			rec := httptest.NewRecorder()
			rec.Header().Set("Set-Cookie", "private=1")
			rec.Header().Set("Retry-After", "12")
			code, _ := strconv.Atoi(r.Header.Get("X-Codex-Turn-State"))
			rec.WriteHeader(code)
			rec.WriteString("private upstream error")
			return rec.Result(), nil
		}
		clone := r.Clone(r.Context())
		clone.URL.Scheme = "http"
		clone.URL.Host = up.Listener.Addr().String()
		return http.DefaultTransport.RoundTrip(clone)
	})
	dial := func(hint, state string, status int) *websocket.Conn {
		h := http.Header{}
		h.Set("X-Codex-Routing-Hint", hint)
		h.Set("X-Codex-Turn-State", state)
		h.Set("Authorization", "Bearer synthetic")
		h.Set("OpenAI-Beta", "beta")
		h.Set("Cookie", "sensitive")
		h.Set("X-Api-Key", "secret")
		c, res, err := websocket.Dial(ctx, f.url+prefix+"/responses", &websocket.DialOptions{HTTPHeader: h})
		if res == nil || res.StatusCode != status || (err == nil) != (status == 101) {
			t.Fatalf("handshake want %d, got %v %v", status, res, err)
		}
		if status == 101 && (res.Header.Get("X-Codex-Turn-State") != "state" || res.Header.Get("Set-Cookie") != "") {
			t.Fatal("bad response headers")
		}
		if status != 101 {
			body, _ := io.ReadAll(res.Body)
			res.Body.Close()
			if res.Header.Get("Set-Cookie") != "" || bytes.Contains(body, []byte("private")) {
				t.Fatal("leaked upstream handshake error")
			}
			if state == "429" && res.Header.Get("Retry-After") != "12" {
				t.Fatal("missing upstream retry delay")
			}
		}
		return c
	}
	for _, hint := range []string{"", "model=b/alias", "model=native;model=b/alias"} {
		dial(hint, "", 426)
	}
	for range cap(n.sockets) {
		n.sockets <- struct{}{}
	}
	dial("model=native", "", 503)
	for range cap(n.sockets) {
		<-n.sockets
	}
	if calls.Load() != 0 {
		t.Fatal("unexpected upstream dial")
	}
	dial("model=native", "redirect", 426)
	if calls.Load() != 1 {
		t.Fatal("followed redirect")
	}
	for _, state := range []string{"403", "426"} {
		dial("model=native", state, 426)
	}
	for _, state := range []string{"disconnect", "timeout", "408", "429", "502", "503"} {
		dial("model=native", state, 503)
	}
	c := dial("model=native;tier=priority", "", 101)
	defer c.CloseNow()
	send := func(src io.Reader) int64 {
		t.Helper()
		dst, err := c.Writer(ctx, websocket.MessageText)
		if err != nil {
			t.Fatal(err)
		}
		want := sha256.New()
		size, err := io.Copy(io.MultiWriter(dst, want), src)
		if err != nil {
			t.Fatal(err)
		}
		if err := dst.Close(); err != nil {
			t.Fatal(err)
		}
		if _, got, err := c.Read(ctx); err != nil || !bytes.Equal(got, want.Sum(nil)) {
			t.Fatal("frame mismatch", err)
		}
		if _, got, err := c.Read(ctx); err != nil || string(got) != event {
			t.Fatal("lost event", err)
		}
		if _, got, err := c.Read(ctx); err != nil || string(got) != completed {
			t.Fatal("lost usage", err)
		}
		return size
	}
	send(strings.NewReader(`{"type":"response.create","model":"native","generate":false}`))
	send(strings.NewReader(`{"type":"response.create","model":"native","previous_response_id":"id","input":[]}`))
	src := largeHistory(`{"type":"response.create","input":[`, `{"role":"user","content":"continue"}],"model":"native"}`)
	if send(src) <= 64<<20 {
		t.Fatal("test must cross the old message limit")
	}
	closed := func(c *websocket.Conn) {
		if _, _, err := c.Read(ctx); err == nil || ctx.Err() != nil {
			t.Fatal("expected immediate disconnect")
		}
	}
	if err := c.Write(ctx, websocket.MessageText, []byte(`{"type":"response.create","model":"b/alias"}`)); err != nil {
		t.Fatal(err)
	}
	closed(c)
	if frames.Load() != 3 {
		t.Fatal("cross-model write")
	}
	if s := f.g.Stats().Subscription; s.Requests != 2 || s.Inflight != 0 || s.Errors != 0 || s.Input != 64 || s.Output != 8 || s.Cached != 16 || s.CacheInput != 64 {
		t.Fatalf("handshakes, warmups or non-terminal frames affected totals: %+v", s)
	}
	c2 := dial("model=native", "", 101)
	defer c2.CloseNow()
	n.Set(integration.Plan{})
	closed(c2)
}

func TestOfficialCreateRejectsAmbiguity(t *testing.T) {
	for _, fields := range []string{`"model":"native","Model":"other"`, `"model":"other","model":"native"`, `"model":"native","Type":"other"`, `"input":[]`} {
		if _, ok := officialCreate(strings.NewReader(`{"type":"response.create",`+fields+`}`), "native"); ok {
			t.Fatal(fields)
		}
	}
}

func mockCodexSocket(t *testing.T, turns, hits *atomic.Int32, reconnect bool) roundTrip {
	var failedHandshake atomic.Bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, err := websocket.Accept(w, r, nil)
		if err != nil {
			t.Error(err)
			return
		}
		defer c.CloseNow()
		c.SetReadLimit(maxBody)
		for {
			_, b, err := c.Read(t.Context())
			if err != nil {
				return
			}
			var req struct{ Generate *bool }
			if _, ok := officialCreate(bytes.NewReader(b), "gpt-6.3-astra"); json.Unmarshal(b, &req) != nil || !ok {
				t.Error("unexpected socket payload")
				return
			}
			id := "warmup"
			if req.Generate == nil || *req.Generate {
				turns.Add(1)
				id = fmt.Sprint(hits.Add(1))
			}
			send := func(event string) {
				if err := c.Write(t.Context(), websocket.MessageText, []byte(event)); err != nil {
					t.Error(err)
				}
			}
			send(fmt.Sprintf(`{"type":"response.created","response":{"id":"resp_%s","status":"in_progress"}}`, id))
			if id != "warmup" {
				send(fmt.Sprintf(`{"type":"response.output_item.done","output_index":0,"item":{"type":"message","id":"msg_%[1]s","role":"assistant","content":[{"type":"output_text","text":"mock-reply-%[1]s"}]}}`, id))
			}
			send(fmt.Sprintf(`{"type":"response.completed","response":{"id":"resp_%s","status":"completed","output":[]}}`, id))
			if reconnect && id == "1" {
				// Drop the established connection after the first completed turn.
				return
			}
		}
	}))
	t.Cleanup(srv.Close)
	if reconnect {
		t.Cleanup(func() {
			if !failedHandshake.Load() || turns.Load() != 2 {
				t.Error("expected two WebSocket turns with a failed handshake in between")
			}
		})
	}
	return func(r *http.Request) (*http.Response, error) {
		if r.URL.String() != "https://chatgpt.com/backend-api/codex/responses" || r.Header.Get("Authorization") != "Bearer fake-native-only" {
			t.Error("wrong mock destination or credential")
			return nil, http.ErrNotSupported
		}
		if reconnect && turns.Load() == 1 && failedHandshake.CompareAndSwap(false, true) {
			return nil, io.ErrUnexpectedEOF
		}
		clone := r.Clone(r.Context())
		clone.URL.Scheme = "http"
		clone.URL.Host = srv.Listener.Addr().String()
		return http.DefaultTransport.RoundTrip(clone)
	}
}
