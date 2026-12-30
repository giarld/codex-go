package proxy

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"codex-go/internal/config"
	"codex-go/internal/integration"
	"github.com/klauspost/compress/zstd"
)

const (
	imageAlpha   = "chatgpt/alpha/target"
	imageBeta    = "chatgpt/beta/target"
	imagePrefix  = "/native/local/v1"
	generatePath = "/images/generations"
	editPath     = "/images/edits"
	imageBody    = `{"model":"gpt-image-2","prompt":"synthetic","future":1.00}`
)

type imageBackend struct {
	*mockCodex
	proof, workspace, token string
	denied                  bool
}

func (b *imageBackend) LookupCodex(slug string) (config.Route, string, bool) {
	route, key, ok := b.mockCodex.LookupCodex(slug)
	return route, key + b.proof, ok
}

func (b *imageBackend) Authorize(ctx context.Context, r config.Route, proof string, force bool) (CodexSession, error) {
	if b.denied {
		return CodexSession{}, fmt.Errorf("private authorization details")
	}
	a, err := b.mockCodex.Authorize(ctx, r, proof, force)
	a.AccountID += b.workspace
	a.Token += b.token
	return a, err
}

func newImageGateway(t *testing.T, images roundTrip) (*Native, *imageBackend) {
	t.Helper()
	f := setup(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/b/v1/responses" {
			t.Error("image request reached third party")
		}
		io.WriteString(w, `{"model":"target"}`)
	})
	n := NewNative(f.g)
	t.Cleanup(n.Close)
	b := &imageBackend{mockCodex: &mockCodex{routes: mockCatalog(f.g.Config()).Routes, life: t.Context()}}
	n.Codex = b
	n.Set(integration.Plan{Active: true, Prefix: imagePrefix, Official: []integration.Mode{{Slug: "native"}}})
	cfg := n.routes.Load()
	cfg.linked = map[string]bool{imageAlpha: true, imageBeta: true}
	n.official.Transport = roundTrip(func(r *http.Request) (*http.Response, error) {
		if r.URL.String() != codexServer+"/responses" {
			return images(r)
		}
		rec := httptest.NewRecorder()
		if r.Header.Get("Upgrade") != "" {
			rec.WriteHeader(426)
		} else {
			rec.Header().Set("Content-Type", "application/json")
			rec.WriteString(`{"model":"target"}`)
		}
		return rec.Result(), nil
	})
	return n, b
}

func imageRequest(n *Native, path, turn, body string) *http.Request {
	r := httptest.NewRequest("POST", imagePrefix+path, strings.NewReader(body))
	r.Host = n.Gateway.Addr()
	r.Header.Set("Authorization", "Bearer primary-only")
	for _, key := range []string{"ChatGPT-Account-Id", "Cookie", "X-Api-Key", "X-Codex-Installation-Id", "X-Codex-Routing-Hint", "X-Codex-Turn-State", "X-Other"} {
		r.Header.Set(key, "primary-only")
	}
	r.Header.Set("X-Codex-Turn-Metadata", fmt.Sprintf(`{"turn_id":%q,"private":"primary-only"}`, turn))
	if path != "/responses" {
		r.URL.RawQuery = "private=primary"
		r.Header.Set("X-Codex-Image-Turn-Id", turn)
	}
	return r
}

func serveImage(t *testing.T, n *Native, r *http.Request, status int) *httptest.ResponseRecorder {
	t.Helper()
	w := httptest.NewRecorder()
	n.ServeHTTP(w, r)
	if w.Code != status {
		t.Fatalf("%s: got %d, want %d: %.200s", r.URL.Path, w.Code, status, w.Body.String())
	}
	return w
}

func startImageTurn(t *testing.T, n *Native, turn, slug string) {
	t.Helper()
	serveImage(t, n, imageRequest(n, "/responses", turn, `{"model":"`+slug+`","input":[]}`), 200)
}

func TestLinkedImagesFollowTurn(t *testing.T) {
	const edit = `{"model":"gpt-image-2","prompt":"edit","images":[{"image_url":"data:image/png;base64,` + mockPixel + `"}]}`
	z, err := zstd.NewWriter(nil)
	if err != nil {
		t.Fatal(err)
	}
	defer z.Close()
	compressed := z.EncodeAll([]byte(edit), nil)
	var calls int
	n, b := newImageGateway(t, func(r *http.Request) (*http.Response, error) {
		calls++
		id := turnID(r.Header)
		path, wire, encoding := generatePath, []byte(imageBody), ""
		event := "image_generation.completed"
		if calls == 2 {
			path, wire, encoding = editPath, compressed, "zstd"
			event = "image_edit.completed"
		}
		body, err := io.ReadAll(r.Body)
		if err != nil || !bytes.Equal(body, wire) || r.ContentLength != int64(len(wire)) || r.Header.Get("Content-Encoding") != encoding {
			t.Error("image payload changed")
		}
		if r.Method != "POST" || r.URL.String() != codexServer+path || r.Host != "chatgpt.com" || r.Header.Get("X-Codex-Image-Turn-Id") != id || r.Header.Get("Authorization") != "Bearer isolated-chatgpt/"+id+"-renewed" || r.Header.Get("ChatGPT-Account-Id") != "workspace-chatgpt/"+id || strings.Contains(fmt.Sprint(r.Header), "primary-only") || len(r.Trailer) != 0 {
			t.Error("wrong image account, headers or destination")
		}
		rec := httptest.NewRecorder()
		rec.Header().Set("Content-Type", "text/event-stream")
		rec.Header().Set("X-Codex-Imagegen-Request-Id", "synthetic")
		for _, key := range []string{"Set-Cookie", "X-Codex-Primary-Used-Percent", "ChatGPT-Account-ID"} {
			rec.Header().Set(key, "must-not-reach-primary")
		}
		fmt.Fprintf(rec, "data: {\"type\":%q,\"usage\":{\"input_tokens\":3,\"output_tokens\":5}}\n\n", event)
		return rec.Result(), nil
	})
	startImageTurn(t, n, "alpha", imageAlpha)
	startImageTurn(t, n, "beta", imageBeta)
	b.token = "-renewed" // Same login, different short-lived token.
	for i, turn := range []string{"alpha", "beta", "alpha"} {
		r := imageRequest(n, generatePath, turn, imageBody)
		if i == 1 {
			r = imageRequest(n, editPath, turn, string(compressed))
			r.Header.Set("Content-Encoding", "zstd")
		}
		r.Trailer = http.Header{"X-Private": {"primary-only"}}
		w := serveImage(t, n, r, 200)
		if !w.Flushed || !strings.Contains(w.Body.String(), ".completed") || strings.Contains(fmt.Sprint(w.Header()), "must-not-reach-primary") || w.Header().Get("X-Codex-Imagegen-Request-Id") != "synthetic" {
			t.Error("response stream or header isolation")
		}
	}
	stats := n.Gateway.Stats()
	a := stats.Providers["chatgpt/alpha"]
	bb := stats.Providers["chatgpt/beta"]
	if calls != 3 || stats.Subscription.Requests != 0 || stats.ThirdParty.Requests != 0 || a.Requests != 3 || bb.Requests != 2 || a.Input != 6 || bb.Output != 5 || a.Errors+bb.Errors != 0 {
		t.Fatalf("incorrect linked image usage: %+v", stats)
	}
}

func TestLinkedImagesFailClosed(t *testing.T) {
	for _, test := range []string{"account", "login", "proof", "removed", "unpublished", "authorization", "logout", "republish", "collision", "failed-collision", "primary", "third-party", "metadata", "missing", "duplicate", "expired", "wrong-model", "private-file", "private-workspace"} {
		t.Run(test, func(t *testing.T) {
			n, b := newImageGateway(t, func(*http.Request) (*http.Response, error) {
				t.Fatal("unauthorized image reached upstream")
				return nil, nil
			})
			life, cancel := context.WithCancel(t.Context())
			defer cancel()
			b.life = life
			startImageTurn(t, n, "one", imageAlpha)
			r := imageRequest(n, editPath, "one", imageBody)
			code := 403
			cfg := n.routes.Load()
			switch test {
			case "account":
				b.workspace = "-changed"
			case "login":
				b.life = t.Context()
			case "proof":
				b.proof = "-changed"
			case "removed":
				delete(b.routes, imageAlpha)
			case "unpublished":
				delete(cfg.linked, imageAlpha)
			case "authorization":
				b.denied = true
			case "logout":
				cancel()
				b.life = t.Context()
			case "republish":
				n.Set(integration.Plan{Active: true, Prefix: imagePrefix})
			case "collision":
				startImageTurn(t, n, "one", imageBeta)
				startImageTurn(t, n, "one", imageAlpha)
			case "failed-collision":
				startImageTurn(t, n, "other", "native")
				b.denied = true
				serveImage(t, n, imageRequest(n, "/responses", "other", `{"model":"`+imageBeta+`","input":[]}`), 403)
				r = imageRequest(n, generatePath, "other", imageBody)
			case "primary":
				startImageTurn(t, n, "one", "native")
			case "third-party":
				startImageTurn(t, n, "one", "b/alias")
			case "metadata":
				r.Header.Set("X-Codex-Turn-Metadata", `{"turn_id":"one","turn_id":"one"}`)
			case "missing":
				r.Header.Del("X-Codex-Turn-Metadata")
			case "duplicate":
				r.Header.Add("X-Codex-Image-Turn-Id", "one")
			case "expired":
				cfg.imageTurns["one"].at = time.Now().Add(-3 * time.Hour)
			case "wrong-model":
				code = 400
				r = imageRequest(n, generatePath, "one", `{"model":"chatgpt/beta/target"}`)
			case "private-file":
				code = 400
				r = imageRequest(n, editPath, "one", `{"model":"gpt-image-2","images":[{"file_id":"primary"}]}`)
			case "private-workspace":
				code = 400
				r = imageRequest(n, editPath, "one", `{"model":"gpt-image-2","account_id":"primary"}`)
			}
			before := n.Gateway.Stats().Providers["chatgpt/alpha"]
			if w := serveImage(t, n, r, code); strings.Contains(w.Body.String(), "private authorization") || before != n.Gateway.Stats().Providers["chatgpt/alpha"] {
				t.Error("local rejection leaked data or counted usage")
			}
		})
	}
}

func TestLinkedImagePrivateFields(t *testing.T) {
	n, _ := newImageGateway(t, func(*http.Request) (*http.Response, error) {
		t.Error("private image metadata reached upstream")
		return nil, http.ErrNotSupported
	})
	startImageTurn(t, n, "private", imageAlpha)
	z, err := zstd.NewWriter(nil)
	if err != nil {
		t.Fatal(err)
	}
	defer z.Close()
	for _, tc := range []struct{ name, field, encoding string }{
		{"account", `"chatgpt_account_id":"primary"`, ""},
		{"nested-cookie", `"images":[{"CoOkIe":"primary"}]`, "zstd"},
		{"metadata", `"metadata":{"internal_chat_message_metadata_passthrough":{}}`, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			body := `{"model":"gpt-image-2",` + tc.field + `}`
			if tc.encoding == "zstd" {
				body = string(z.EncodeAll([]byte(body), nil))
			}
			r := imageRequest(n, editPath, "private", body)
			r.Header.Set("Content-Encoding", tc.encoding)
			serveImage(t, n, r, 400)
		})
	}
}

func TestLinkedImagePendingCollision(t *testing.T) {
	for _, status := range []int{200, 403} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			n, _ := newImageGateway(t, func(*http.Request) (*http.Response, error) {
				t.Fatal("pending or conflicting turn reached Images")
				return nil, nil
			})
			prior := n.official.Transport
			// Interleave beta's entire request before alpha receives its first
			// response. Both successful and failed attempts must block the ID.
			n.official.Transport = roundTrip(func(r *http.Request) (*http.Response, error) {
				if r.Method == "POST" && r.URL.String() == codexServer+"/responses" {
					if r.Header.Get("Authorization") == "Bearer isolated-chatgpt/beta" {
						rec := httptest.NewRecorder()
						rec.WriteHeader(status)
						rec.WriteString(`{"model":"target"}`)
						return rec.Result(), nil
					}
					serveImage(t, n, imageRequest(n, generatePath, "shared", imageBody), 403)
					serveImage(t, n, imageRequest(n, "/responses", "shared", `{"model":"`+imageBeta+`","input":[]}`), status)
					serveImage(t, n, imageRequest(n, generatePath, "shared", imageBody), 403)
				}
				return prior.RoundTrip(r)
			})
			startImageTurn(t, n, "shared", imageAlpha)
			serveImage(t, n, imageRequest(n, editPath, "shared", imageBody), 403)
		})
	}
}

func TestLinkedImageLateGrant(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var cfg nativeRoutes
		h := http.Header{}
		h.Set("X-Codex-Image-Turn-Id", "reused")
		h.Set("X-Codex-Turn-Metadata", `{"turn_id":"reused"}`)
		owner := imageOwner{slug: imageAlpha, revoked: t.Context().Done()}
		reserve := func() func() {
			return cfg.imageGrant(cfg.rememberTurn("reused", imageOwner{slug: imageAlpha}), owner)
		}
		first, second := reserve(), reserve()
		time.Sleep(imageTurnTTL)
		first()
		if _, ok := cfg.imageOwner(h); ok {
			t.Fatal("late reply reactivated an expired reservation")
		}
		current := reserve()
		second()
		if _, ok := cfg.imageOwner(h); ok {
			t.Fatal("old reply activated the replacement reservation")
		}
		current()
		if got, ok := cfg.imageOwner(h); !ok || got != owner {
			t.Fatal("current reply could not activate its own reservation")
		}
	})
}

func TestLinkedImageHTTPGrant(t *testing.T) {
	for _, tc := range []struct {
		name, kind, data string
		allowed          bool
	}{
		{"failed", "text/event-stream", `data: {"type":"response.failed","response":{"status":"failed","error":{"code":"usage_limit_reached"}}}`, false},
		{"error", "text/event-stream", `data: {"type":"error","error":{"message":"denied"}}`, false},
		{"heartbeat", "text/event-stream", ": keepalive", false},
		{"quota", "text/event-stream", `data: {"type":"codex.rate_limits"}`, false},
		{"nested-error", "text/event-stream", `data: {"type":"response.completed","response":{"error":{"code":"bad"}}}`, false},
		{"json-error", "application/json", `{"error":{"code":"denied"}}`, false},
		{"json-failed", "application/json", `{"status":"failed"}`, false},
		{"invalid-json", "application/json", `{"model":`, false},
		{"created", "text/event-stream", `data: {"type":"response.created","response":{"status":"in_progress"}}`, true},
		{"tool", "text/event-stream", `data: {"type":"response.output_item.done","item":{"type":"function_call"}}`, true},
		{"complete", "application/json", `{"status":"completed","model":"target"}`, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			n, _ := newImageGateway(t, nil)
			prior := n.official.Transport
			n.official.Transport = roundTrip(func(r *http.Request) (*http.Response, error) {
				if r.Method != "POST" {
					return prior.RoundTrip(r)
				}
				rec := httptest.NewRecorder()
				rec.Header().Set("Content-Type", tc.kind)
				rec.WriteString(tc.data + "\n\n")
				return rec.Result(), nil
			})
			startImageTurn(t, n, "http", imageAlpha)
			h := imageRequest(n, generatePath, "http", imageBody).Header
			if owner, ok := n.routes.Load().imageOwner(h); ok != tc.allowed || ok && owner.slug != imageAlpha {
				t.Fatalf("unexpected HTTP grant: allowed=%t", ok)
			}
		})
	}
}

func TestLinkedImageEarlyHints(t *testing.T) {
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Set-Cookie", "mock=synthetic")
		w.Header().Set("ChatGPT-Account-Id", "linked")
		w.WriteHeader(http.StatusEarlyHints)
		clear(w.Header())
		w.Header().Set("X-Request-Id", "final")
		io.WriteString(w, `{"data":[]}`)
	}))
	defer up.Close()
	n, _ := newImageGateway(t, func(r *http.Request) (*http.Response, error) {
		// Keep the reverse proxy's 1xx trace hook on this local request.
		x := r.Clone(r.Context())
		x.URL.Scheme, x.URL.Host = "http", up.Listener.Addr().String()
		return up.Client().Transport.RoundTrip(x)
	})
	startImageTurn(t, n, "hints", imageAlpha)
	// ResponseRecorder captures the first WriteHeader, including an unwanted 103.
	w := serveImage(t, n, imageRequest(n, generatePath, "hints", imageBody), 200)
	h := w.Result().Header
	if h.Get("Set-Cookie") != "" || h.Get("ChatGPT-Account-Id") != "" || h.Get("Cache-Control") != "no-store" || h.Get("X-Request-Id") != "final" || w.Body.String() != `{"data":[]}` {
		t.Fatal("early hints leaked or changed the final response")
	}
}

func TestLinkedImageResponseTrailers(t *testing.T) {
	// Use a real HTTP transport: it fills Response.Trailer only at EOF.
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Trailer", "Set-Cookie, ChatGPT-Account-ID, X-Codex-Primary-Used-Percent")
		w.Header().Set("X-Request-Id", "request")
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `{"data":[]}`)
		w.Header().Set("Set-Cookie", "mock=synthetic")
		w.Header().Set("ChatGPT-Account-ID", "mock")
		w.Header().Set("X-Codex-Primary-Used-Percent", "77")
	}))
	defer up.Close()
	n, _ := newImageGateway(t, func(r *http.Request) (*http.Response, error) {
		return up.Client().Get(up.URL)
	})
	startImageTurn(t, n, "trailers", imageAlpha)
	w := serveImage(t, n, imageRequest(n, generatePath, "trailers", imageBody), 200)
	res := w.Result()
	defer res.Body.Close()
	if len(res.Trailer) != 0 || res.Header.Get("Trailer") != "" || res.Header.Get("X-Request-Id") != "request" || w.Body.String() != `{"data":[]}` {
		t.Fatal("linked response trailers leaked or image changed")
	}
}

func TestLinkedImageUpstreamFailure(t *testing.T) {
	var status, calls int
	n, _ := newImageGateway(t, func(r *http.Request) (*http.Response, error) {
		calls++
		if r.Header.Get("Authorization") != "Bearer isolated-chatgpt/alpha" {
			t.Error("fallback to primary")
		}
		if status == 0 {
			return nil, io.ErrUnexpectedEOF
		}
		rec := httptest.NewRecorder()
		rec.Header().Set("Location", "https://example.invalid/")
		rec.Header().Set("Retry-After", "12")
		rec.WriteHeader(status)
		rec.WriteString("private upstream details")
		return rec.Result(), nil
	})
	startImageTurn(t, n, "a", imageAlpha)
	for i, tc := range []struct{ upstream, want int }{{401, 403}, {403, 403}, {429, 429}, {503, 503}, {307, 502}, {0, 502}} {
		status = tc.upstream
		w := serveImage(t, n, imageRequest(n, generatePath, "a", imageBody), tc.want)
		if calls != i+1 || w.Header().Get("Location") != "" || status == 429 && w.Header().Get("Retry-After") != "12" || strings.Contains(w.Body.String(), "private") {
			t.Error("linked error leaked or was replayed")
		}
	}
	stats := n.Gateway.Stats()
	if stats.Subscription.Requests != 0 || stats.Providers["chatgpt/alpha"].Errors != int64(calls) {
		t.Error("failure attribution")
	}
}

func TestLinkedImageCancellation(t *testing.T) {
	for _, op := range []string{"logout", "republish"} {
		t.Run(op, func(t *testing.T) {
			sent := make(chan struct{})
			n, b := newImageGateway(t, func(r *http.Request) (*http.Response, error) {
				close(sent)
				select {
				case <-r.Context().Done():
					return nil, r.Context().Err()
				case <-time.After(3 * time.Second):
					t.Error("image not canceled")
					return nil, io.ErrUnexpectedEOF
				}
			})
			life, cancel := context.WithCancel(t.Context())
			defer cancel()
			b.life = life
			startImageTurn(t, n, "pending", imageAlpha)
			done := make(chan struct{})
			go func() {
				defer close(done)
				n.ServeHTTP(httptest.NewRecorder(), imageRequest(n, editPath, "pending", imageBody))
			}()
			select {
			case <-sent:
			case <-done:
				t.Fatal("no image sent")
			case <-time.After(3 * time.Second):
				t.Fatal("image stalled")
			}
			if op == "logout" {
				cancel()
			} else {
				n.Set(integration.Plan{Active: true, Prefix: imagePrefix})
			}
			<-done
			serveImage(t, n, imageRequest(n, editPath, "pending", imageBody), 403)
		})
	}
}

func TestLinkedImagesConcurrent(t *testing.T) {
	n, _ := newImageGateway(t, func(r *http.Request) (*http.Response, error) {
		expected := "chatgpt/" + turnID(r.Header)
		if r.Header.Get("Authorization") != "Bearer isolated-"+expected || r.Header.Get("ChatGPT-Account-ID") != "workspace-"+expected {
			t.Error("mixed concurrent image logins")
		}
		rec := httptest.NewRecorder()
		rec.Header().Set("Content-Type", "application/json")
		rec.WriteString(`{"usage":{"input_tokens":1,"output_tokens":2}}`)
		return rec.Result(), nil
	})
	startImageTurn(t, n, "alpha", imageAlpha)
	startImageTurn(t, n, "beta", imageBeta)
	const perLogin = 8
	var wg sync.WaitGroup
	for range perLogin {
		for _, turn := range []string{"alpha", "beta"} {
			wg.Go(func() {
				w := httptest.NewRecorder()
				n.ServeHTTP(w, imageRequest(n, generatePath, turn, imageBody))
				if w.Code != 200 {
					t.Errorf("concurrent image status=%d", w.Code)
				}
			})
		}
	}
	wg.Wait()
	stats := n.Gateway.Stats()
	for _, provider := range []string{"chatgpt/alpha", "chatgpt/beta"} {
		c := stats.Providers[provider]
		if c.Requests != perLogin+1 || c.Inflight != 0 || c.Reported != perLogin || c.Errors != 0 || c.Output != 2*perLogin {
			t.Fatalf("concurrent %s usage: %+v", provider, c)
		}
	}
}

func TestImageInvalidFrameRevokesHeader(t *testing.T) {
	var cfg nativeRoutes
	h := http.Header{}
	h.Set("X-Codex-Image-Turn-Id", "legacy")
	h.Set("X-Codex-Turn-Metadata", `{"turn_id":"legacy"}`)
	cfg.rememberTurn("legacy", imageOwner{})
	r, err := nativeModel(strings.NewReader(`{"type":"response.create","model":"chatgpt/alpha/target","client_metadata":{"turn_id":null}}`), true)
	if err != nil {
		t.Fatal(err)
	}
	owner := imageOwner{slug: imageAlpha}
	r.warmup = true
	cfg.rememberSocketTurn(r, turnID(h), owner)
	if got, ok := cfg.imageOwner(h); !ok || got.slug != "" {
		t.Fatal("warmup changed the primary grant")
	}
	r.warmup = false
	if cfg.rememberSocketTurn(r, turnID(h), owner) != nil {
		t.Fatal("invalid frame reserved the handshake turn")
	}
	if _, ok := cfg.imageOwner(h); ok {
		t.Fatal("invalid linked frame retained the primary grant")
	}
}

func TestImageSocketTurn(t *testing.T) {
	for _, tc := range []struct{ fields, want string }{
		{`{}`, "legacy"},
		{`{"turn_id":"new"}`, "new"},
		{`{"x-codex-turn-metadata":"{\"turn_id\":\"new\"}"}`, "new"},
		{`{"turn_id":"other","x-codex-turn-metadata":"{\"turn_id\":\"new\"}"}`, ""},
		{`{"turn_id":"one","x-codex-turn-metadata":"invalid"}`, ""},
		{`{"turn_id":[]}`, ""},
		{`{"turn_id":"` + strings.Repeat("x", 129) + `"}`, ""},
	} {
		r, err := nativeModel(strings.NewReader(`{"type":"response.create","model":"model","client_metadata":`+tc.fields+`}`), true)
		if err != nil || r.socketTurn("legacy") != tc.want {
			t.Errorf("invalid image turn resolution for %s: %q, %v", tc.fields, r.socketTurn("legacy"), err)
		}
	}
}
