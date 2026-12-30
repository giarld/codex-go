package proxy

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"codex-go/internal/config"
	"github.com/coder/websocket"
)

type mockCodex struct {
	routes map[string]config.Route
	life   context.Context
}

func (m *mockCodex) LookupCodex(slug string) (config.Route, string, bool) {
	r, ok := m.routes[slug]
	return r, "proof-" + r.ProviderID, ok
}
func (m *mockCodex) Authorize(_ context.Context, r config.Route, proof string, force bool) (CodexSession, error) {
	return CodexSession{Token: "isolated-" + r.ProviderID, AccountID: "workspace-" + r.ProviderID, Life: m.life}, nil
}

type warmBackend struct {
	*mockCodex
	prepared []string
}

func (m *warmBackend) Prewarm(ctx context.Context, r config.Route, proof string) {
	if ctx != m.life || proof != "proof-"+r.ProviderID {
		panic("foreign publication")
	}
	m.prepared = append(m.prepared, r.ProviderID)
}

func TestPrepareLinkedProfile(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const slug = "chatgpt/alpha/target"
		b := &warmBackend{mockCodex: &mockCodex{life: t.Context(), routes: map[string]config.Route{
			slug: {ProviderID: "chatgpt/alpha", Slug: slug, Model: config.Model{ID: "target"}},
		}}}
		n := &Native{Codex: b}
		for _, aliases := range []map[string]bool{
			{}, {"chatgpt/alpha/withdrawn": true}, {slug: true, "chatgpt/beta/target": true},
		} {
			n.prepareLinked(&nativeRoutes{lifetime: t.Context(), linked: aliases})
		}
		synctest.Wait()
		if len(b.prepared) != 0 {
			t.Fatal("guessed an account for a missing or ambiguous publication")
		}
		routes := &nativeRoutes{lifetime: t.Context(), linked: map[string]bool{slug: true, "chatgpt/alpha/other": true}}
		n.prepareLinked(routes)
		n.prepareLinked(routes)
		synctest.Wait()
		if len(b.prepared) != 1 || b.prepared[0] != "chatgpt/alpha" {
			t.Fatal("expected one published profile")
		}
		time.Sleep(6 * time.Minute)
		n.prepareLinked(routes)
		synctest.Wait()
		if len(b.prepared) != 2 {
			t.Fatal("could not prepare the same publication after idle")
		}
	})
}

func TestLinkedContinuationRequiresValidatedCompletion(t *testing.T) {
	f := setup(t, func(http.ResponseWriter, *http.Request) { t.Error("unexpected request") })
	s := f.g.active.Load()
	route := mockCatalog(f.g.Config()).Routes["chatgpt/alpha/target"]
	o := s.routeOrigin(route, codexServer, "synthetic")
	for _, test := range []struct{ data, want string }{
		{`{"type":"response.completed","response":{"id":"ok","status":"completed"}}`, "ok"},
		{`{"type":"response.completed","response":{"id":"incomplete","status":"incomplete"}}`, ""},
		{`{"type":"response.completed","response":{"id":"partial","error":{"code":"bad"}}}`, ""},
		{`{"type":"response.completed","response":{"id":"first","id":"second"}}`, ""},
		{`{"type":"response.failed","response":{"id":"failed"}}`, ""},
	} {
		p := linkedStream{previous: "old", pending: []*linkedTurn{{rec: originRecorder{origin: o, linked: true}}}}
		p.observe([]byte(test.data))
		if len(p.pending) != 0 || p.previous != test.want {
			t.Fatalf("continuation %q, want %q", p.previous, test.want)
		}
	}
}

func mockLinkedSocket(t *testing.T, reply http.HandlerFunc, turns *atomic.Int32) roundTrip {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, err := websocket.Accept(w, r, nil)
		if err != nil {
			t.Error(err)
			return
		}
		defer c.CloseNow()
		c.SetReadLimit(maxBody)
		for {
			kind, data, err := c.Read(t.Context())
			if err != nil {
				return
			}
			var q struct {
				Type, Model string
				Generate    *bool
			}
			if kind != websocket.MessageText || json.Unmarshal(data, &q) != nil || q.Type != "response.create" || q.Model != "target" || bytes.Contains(data, []byte(`"client_metadata"`)) {
				t.Error("invalid linked frame")
				return
			}
			if q.Generate != nil && !*q.Generate {
				for _, b := range []string{`{"type":"response.created","response":{"id":"ws-init","status":"in_progress"}}`, `{"type":"response.completed","response":{"id":"ws-init","status":"completed","output":[]}}`} {
					if c.Write(t.Context(), kind, []byte(b)) != nil {
						return
					}
				}
				continue
			}
			turns.Add(1)
			req := httptest.NewRequest("POST", "/b/v1/responses", bytes.NewReader(data))
			req.Header.Set("Authorization", "Bearer secret-b")
			rec := httptest.NewRecorder()
			reply(rec, req)
			if rec.Code == http.StatusPartialContent {
				_ = c.Write(t.Context(), kind, rec.Body.Bytes())
				return
			}
			for _, line := range strings.Split(rec.Body.String(), "\n") {
				if msg, ok := strings.CutPrefix(line, "data: "); ok {
					if c.Write(t.Context(), kind, []byte(msg)) != nil {
						return
					}
				}
			}
		}
	}))
	t.Cleanup(server.Close)
	return func(r *http.Request) (*http.Response, error) {
		checkIsolated(t, r)
		x := r.Clone(r.Context())
		x.URL.Scheme = "http"
		x.URL.Host = server.Listener.Addr().String()
		return http.DefaultTransport.RoundTrip(x)
	}
}

func checkIsolated(t *testing.T, r *http.Request) {
	t.Helper()
	if r.URL.String() != codexServer+"/responses" || r.Header.Get("Authorization") != "Bearer isolated-chatgpt/alpha" || r.Header.Get("ChatGPT-Account-ID") != "workspace-chatgpt/alpha" || r.Header.Get("Cookie") != "" || r.Header.Get("X-Api-Key") != "" || r.Header.Get("X-Codex-Routing-Hint") != "model=target" {
		t.Error("linked account destination, model hint or credentials were mixed")
	}
}

func TestLinkedIdentityAndFallback(t *testing.T) {
	const slug = "chatgpt/alpha/target"
	const prefix = "/native/secret/v1"
	var n *Native
	f := setup(t, func(http.ResponseWriter, *http.Request) { t.Error("linked credentials sent to provider") }, func(g *Gateway) http.Handler { n = NewNative(g); return n })
	defer n.Close()
	life, cancel := context.WithCancel(t.Context())
	defer cancel()
	n.Codex = &mockCodex{routes: mockCatalog(f.g.Config()).Routes, life: life}
	n.routes.Store(&nativeRoutes{lifetime: life, cancel: cancel, prefix: prefix, linked: map[string]bool{slug: true}})
	var mode, attempts, posts, frames atomic.Int32
	var interrupt atomic.Bool
	ws := mockLinkedSocket(t, func(w http.ResponseWriter, r *http.Request) {
		if frames.Load() == 1 {
			raw, err := io.ReadAll(r.Body)
			if err != nil || !bytes.Contains(raw, []byte(`"service_tier":"priority"`)) {
				t.Error("HTTP to WebSocket lost Fast")
			}
		}
		if interrupt.Load() {
			w.WriteHeader(http.StatusPartialContent)
			io.WriteString(w, `{"type":"response.created","response":{"id":"in-progress"}}`)
			return
		}
		io.WriteString(w, "data: "+`{"type":"codex.rate_limits","rate_limits":{"primary":{"used_percent":34}}}`+"\n\n")
		io.WriteString(w, "data: "+`{"type":"response.completed","response":{"status":"completed","id":"ws-1","model":"target","usage":{"input_tokens":7,"output_tokens":2}}}`+"\n\n")
	}, &frames)
	n.official.Transport = roundTrip(func(r *http.Request) (*http.Response, error) {
		checkIsolated(t, r)
		rec := httptest.NewRecorder()
		if r.Header.Get("Upgrade") != "" {
			attempts.Add(1)
			if mode.Load() == 101 {
				return ws(r)
			}
			if mode.Load() == 0 {
				return nil, context.DeadlineExceeded
			}
			rec.Header().Set("Retry-After", "15")
			rec.WriteHeader(int(mode.Load()))
			return rec.Result(), nil
		}
		posts.Add(1)
		raw, _ := io.ReadAll(r.Body)
		if !bytes.Contains(raw, []byte(`"service_tier":"priority"`)) {
			t.Error("HTTP fallback lost Fast")
		}
		if bytes.Contains(raw, []byte("private")) || bytes.Contains(raw, []byte("chatgpt/")) || !bytes.Contains(raw, []byte(`"model":"target"`)) || bytes.Contains(raw, []byte("response.create")) {
			t.Error("bad HTTP payload")
		}
		rec.Header().Set("Content-Type", "text/event-stream")
		rec.Header().Set("X-Codex-Primary-Used-Percent", "33")
		io.WriteString(rec, "data: "+`{"type":"response.completed","response":{"model":"target","status":"completed","id":"http-1"}}`+"\n\n")
		return rec.Result(), nil
	})
	req := func(code int, body string) string {
		r := f.req(body)
		r.URL.Path = prefix + "/responses"
		r.Header.Set("X-Codex-Turn-Metadata", `{"turn_id":"http-to-ws"}`)
		r.Header.Set("ChatGPT-Account-ID", "private")
		r.Header.Set("Cookie", "private")
		r.Header.Set("X-Api-Key", "private")
		return f.do(t, r, code)
	}
	const payload = `{"model":"chatgpt/alpha/target","service_tier":"priority","input":[{"role":"user","content":"test"}],"client_metadata":{"private":true}}`
	mode.Store(101)
	if b := req(200, payload); !strings.Contains(b, slug) || strings.Contains(b, "codex.rate_limits") || frames.Load() != 1 || posts.Load() != 0 {
		t.Fatal("failed to prefer socket")
	}
	checkTurn := func(id string, want bool) {
		t.Helper()
		owner, ok := n.routes.Load().imageOwner(imageRequest(n, generatePath, id, imageBody).Header)
		if ok != want || ok && owner.slug != slug {
			t.Fatalf("unexpected image grant: %s, allowed=%v", id, ok)
		}
	}
	checkTurn("http-to-ws", true)
	if q, ok := n.PlanQuota("chatgpt/alpha"); !ok || q.Transport != "WebSocket" || q.Primary == nil || *q.Primary.Used != 34 {
		t.Fatal("lost linked rate limits")
	} else if q.Timing == nil || q.Timing.FirstEventMS == nil || q.Timing.FirstTextMS != nil || q.Timing.Reused || q.Timing.BodyBytes == 0 {
		t.Fatal("incorrect HTTP to WebSocket timing")
	} else if q.Timing.InputTokens == nil || *q.Timing.InputTokens != 7 || q.Timing.OutputTokens == nil || *q.Timing.OutputTokens != 2 || q.Timing.CachedTokens != nil {
		t.Fatal("incorrect usage or missing cache report counted as a miss")
	}
	mode.Store(426)
	if b := req(200, payload); !strings.Contains(b, slug) || posts.Load() != 1 {
		t.Fatal("HTTP fallback failed")
	}
	if q, ok := n.PlanQuota("chatgpt/alpha"); !ok || q.Transport != "HTTP" || q.Primary == nil || *q.Primary.Used != 33 {
		t.Fatal("wrong account observation")
	} else if q.Timing == nil || q.Timing.FirstEventMS == nil || q.Timing.Reused || q.Timing.Incremental || q.Timing.InputTokens != nil {
		t.Fatal("incorrect HTTP fallback timing")
	}
	mode.Store(429)
	req(429, payload)
	mode.Store(401)
	req(403, payload)
	if attempts.Load() != 5 || posts.Load() != 1 {
		t.Fatal("retry or fallback after auth or quota failure")
	}
	req(403, strings.Replace(payload, "alpha", "beta", 1))
	req(409, strings.Replace(payload, `"model"`, `"previous_response_id":"foreign","model"`, 1))
	if attempts.Load() != 5 {
		t.Fatal("unpublished or cross-account request caused an outbound dial")
	}
	handshake := func() (*websocket.Conn, *http.Response, error) {
		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		defer cancel()
		headers := http.Header{}
		headers.Set("Authorization", "Bearer private")
		headers.Set("X-Codex-Routing-Hint", "model="+slug)
		return websocket.Dial(ctx, "ws"+strings.TrimPrefix(f.url, "http")+prefix+"/responses", &websocket.DialOptions{HTTPHeader: headers})
	}
	for _, code := range []int32{0, 408, 429, 500, 502, 503, 504, 426} {
		mode.Store(code)
		_, res, err := handshake()
		if err == nil || res == nil {
			t.Fatalf("handshake failure %d: %v", code, err)
		}
		res.Body.Close()
		want := http.StatusServiceUnavailable
		if code == 426 {
			want = http.StatusUpgradeRequired
		}
		if res.StatusCode != want || code != 0 && code != 426 && res.Header.Get("Retry-After") != "15" {
			t.Errorf("upstream %d returned %d, Retry-After=%q", code, res.StatusCode, res.Header.Get("Retry-After"))
		}
	}
	if posts.Load() != 1 {
		t.Fatal("unexpected POST on a failed WebSocket handshake")
	}
	mode.Store(101)
	dial := func() *websocket.Conn {
		c, _, err := handshake()
		if err != nil {
			t.Fatal(err)
		}
		return c
	}
	const create = `{"type":"response.create","model":"chatgpt/alpha/target","input":[]}`
	send := func(c *websocket.Conn, body string, success bool) {
		t.Helper()
		ctx, done := context.WithTimeout(t.Context(), 4*time.Second)
		defer done()
		if err := c.Write(ctx, websocket.MessageText, []byte(body)); err != nil {
			t.Fatal(err)
		}
		_, b, err := c.Read(ctx)
		if success && (err != nil || !bytes.Contains(b, []byte(slug))) || !success && err == nil {
			t.Fatalf("unexpected socket reply ok=%v err=%v", success, err)
		}
	}
	c := dial()
	defer c.CloseNow()
	warm, stop := context.WithTimeout(t.Context(), 4*time.Second)
	defer stop()
	if err := c.Write(warm, websocket.MessageText, []byte(strings.Replace(create, `"input"`, `"generate":false,"client_metadata":{"turn_id":"warmup"},"input"`, 1))); err != nil {
		t.Fatal(err)
	}
	for _, typ := range []string{"response.created", "response.completed"} {
		if _, b, err := c.Read(warm); err != nil || !bytes.Contains(b, []byte(typ)) {
			t.Fatal("missing warmup", typ, err)
		}
	}
	if q, _ := n.PlanQuota("chatgpt/alpha"); q.Transport != "HTTP" {
		t.Fatal("warmup replaced the last generation")
	}
	checkTurn("warmup", false)
	send(c, strings.Replace(create, `"input"`, `"client_metadata":{"turn_id":"ws-first","x-codex-turn-metadata":"{\"turn_id\":\"ws-first\"}"},"input"`, 1), true)
	checkTurn("ws-first", true)
	first, _ := n.PlanQuota("chatgpt/alpha")
	if first.Timing == nil || first.Timing.Reused || first.Timing.Incremental {
		t.Fatal("warmup consumed the connection timings")
	}
	const output = `{"type":"function_call_output","call_id":"tool","output":"synthetic"}`
	send(c, `{"input":[`+output+`],"previous_response_id":"ws-1","type":"response.create","model":"`+slug+`","client_metadata":{"x-codex-turn-metadata":"{\"turn_id\":\"ws-second\"}"}}`, true)
	checkTurn("ws-second", true)
	next, _ := n.PlanQuota("chatgpt/alpha")
	if next.Timing == nil || !next.Timing.Reused || !next.Timing.Incremental || next.Timing.AuthMS != 0 || next.Timing.HandshakeMS != 0 || first.Timing.Reused {
		t.Fatal("incremental create did not separate connection and response timings")
	}
	send(c, strings.Replace(`{"client_metadata":{"turn_id":"rejected"},`+create[1:], "alpha", "beta", 1), false)
	checkTurn("rejected", false)
	c = dial()
	defer c.CloseNow()
	send(c, strings.Replace(create, `"input"`, `"previous_response_id":"ws-1","input"`, 1), false)
	for _, suffix := range []string{"", `,"previous_response_id":null`, `,"previous_response_id":""`, `,"previous_response_id":"foreign"`, `,"Previous_Response_Id":"ws-1"`} {
		c := dial()
		send(c, `{"type":"response.create","model":"`+slug+`","input":[`+output+`]`+suffix+`}`, false)
		c.CloseNow()
	}
	if frames.Load() != 3 {
		t.Fatal("foreign frame forwarded")
	}
	interrupt.Store(true)
	r := f.req(payload)
	r.URL.Path = prefix + "/responses"
	resp, err := f.client.Do(r)
	if err != nil {
		t.Fatal(err)
	}
	partial, err := io.ReadAll(resp.Body)
	resp.Body.Close()
	if err == nil || !bytes.Contains(partial, []byte("response.created")) || frames.Load() != 4 || posts.Load() != 1 {
		t.Fatal("interrupted generation silently completed or retried")
	}
	interrupt.Store(false)
	c = dial()
	defer c.CloseNow()
	// Metadata is discarded during the one-pass scan. Even with no usable
	// temp directory the small sanitized frame must not need a raw spool.
	missing := filepath.Join(t.TempDir(), "missing")
	for _, key := range []string{"TMPDIR", "TMP", "TEMP"} {
		t.Setenv(key, missing)
	}
	send(c, `{"client_metadata":{"ignored":"`+strings.Repeat("x", spoolBlock)+`"},`+create[1:], true)
	if q, _ := n.PlanQuota("chatgpt/alpha"); q.Timing == nil || q.Timing.BodyBytes != first.Timing.BodyBytes {
		t.Fatal("dropped metadata changed the forwarded request size")
	}
	// An ambiguous frame must not leave either ID usable, even when one
	// was already granted to the primary login on a different connection.
	n.routes.Load().rememberTurn("prior-primary", imageOwner{})
	send(c, `{"client_metadata":{"turn_id":"prior-primary","x-codex-turn-metadata":"{\"turn_id\":\"ws-first\"}"},`+create[1:], true)
	checkTurn("prior-primary", false)
	checkTurn("ws-first", false)
	checkTurn("ws-second", true)
	cancel()
	ctx, done := context.WithTimeout(t.Context(), 2*time.Second)
	defer done()
	if _, _, err := c.Read(ctx); err == nil || ctx.Err() != nil {
		t.Fatal("session remained active on logout")
	}
}
