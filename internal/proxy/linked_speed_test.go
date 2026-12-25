package proxy

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"
)

type countedSocket struct {
	io.ReadWriteCloser
	sent *atomic.Int64
}

func (c countedSocket) Write(b []byte) (int, error) {
	n, err := c.ReadWriteCloser.Write(b)
	c.sent.Add(int64(n))
	return n, err
}

// Count actual WebSocket bytes, excluding the handshake. Check both the
// ordinary create and the short prefix used by the HTTP-to-WebSocket bridge.
func TestLinkedCompressionAndStreaming(t *testing.T) {
	for _, downstream := range []string{"WebSocket", "HTTP"} {
		t.Run(downstream, func(t *testing.T) {
			const slug = "chatgpt/alpha/target"
			const prefix = "/native/test/v1"
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			var n *Native
			f := setup(t, func(http.ResponseWriter, *http.Request) { t.Error("unexpected provider") },
				func(g *Gateway) http.Handler { n = NewNative(g); return n })
			defer n.Close()
			n.Codex = &mockCodex{routes: mockCatalog(f.g.Config()).Routes, life: ctx}
			n.routes.Store(&nativeRoutes{lifetime: ctx, cancel: cancel, prefix: prefix, linked: map[string]bool{slug: true}})

			description := strings.Repeat("Synthetic tool description. ", 1500)
			body := `{"model":"` + slug + `","input":[],"tools":[{"type":"function","name":"test","description":"` + description + `"}]}`
			delta := `{"type":"response.output_text.delta","delta":"` + strings.Repeat("text", 500) + `"}`
			const done = `{"type":"response.completed","response":{"id":"one","model":"target","status":"completed"}}`
			received := make(chan struct{})
			up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				c, err := websocket.Accept(w, r, &websocket.AcceptOptions{CompressionMode: websocket.CompressionNoContextTakeover})
				if err != nil {
					t.Error(err)
					return
				}
				defer c.CloseNow()
				c.SetReadLimit(maxBody)
				kind, data, err := c.Read(ctx)
				if err != nil || kind != websocket.MessageText || !json.Valid(data) || !bytes.Contains(data, []byte(description)) ||
					!bytes.Contains(data, []byte(`"type":"response.create"`)) || bytes.Contains(data, []byte("service_tier")) {
					t.Error("unexpected create or service tier", err)
					return
				}
				if err := c.Write(ctx, kind, []byte(delta)); err != nil {
					t.Error(err)
					return
				}
				// Holding back completion proves the first event is not buffered.
				select {
				case <-received:
					if err := c.Write(ctx, kind, []byte(done)); err != nil {
						t.Error(err)
					}
				case <-ctx.Done():
					t.Error("delta never reached the client")
				}
			}))
			defer up.Close()
			var sent atomic.Int64
			n.official.Transport = roundTrip(func(r *http.Request) (*http.Response, error) {
				checkIsolated(t, r)
				x := r.Clone(r.Context())
				x.URL.Scheme, x.URL.Host = "http", up.Listener.Addr().String()
				res, err := http.DefaultTransport.RoundTrip(x)
				if err == nil && res.StatusCode == http.StatusSwitchingProtocols {
					res.Body = countedSocket{res.Body.(io.ReadWriteCloser), &sent}
				}
				return res, err
			})
			if downstream == "WebSocket" {
				h := make(http.Header)
				h.Set("Authorization", "Bearer local")
				h.Set("X-Codex-Routing-Hint", "model="+slug)
				c, _, err := websocket.Dial(ctx, f.url+prefix+"/responses", &websocket.DialOptions{HTTPHeader: h})
				if err != nil {
					t.Fatal(err)
				}
				defer c.CloseNow()
				if err := c.Write(ctx, websocket.MessageText, []byte(`{"type":"response.create",`+body[1:])); err != nil {
					t.Fatal(err)
				}
				if _, b, err := c.Read(ctx); err != nil || string(b) != delta {
					t.Fatal("lost text delta", err)
				}
				close(received)
				if _, b, err := c.Read(ctx); err != nil || !bytes.Contains(b, []byte(slug)) {
					t.Fatal("lost completion", err)
				}
			} else {
				r := f.req(body).WithContext(ctx)
				r.URL.Path = prefix + "/responses"
				res, err := f.client.Do(r)
				if err != nil {
					t.Fatal(err)
				}
				defer res.Body.Close()
				reader := bufio.NewReader(res.Body)
				if line, err := reader.ReadString('\n'); err != nil || line != "data: "+delta+"\n" {
					t.Fatal("lost SSE delta", err)
				}
				close(received)
				if rest, err := io.ReadAll(reader); err != nil || !bytes.Contains(rest, []byte(slug)) {
					t.Fatal("lost SSE completion", err)
				}
			}
			if size := sent.Load(); size <= 0 || size > int64(len(body)/2) {
				t.Fatalf("large repetitive create was not compressed: %d bytes", size)
			}
		})
	}
}

func TestLinkedCompletionDoesNotWaitForDisk(t *testing.T) {
	f := setup(t, func(http.ResponseWriter, *http.Request) { t.Error("unexpected provider") })
	s := f.g.active.Load()
	route := mockCatalog(f.g.Config()).Routes["chatgpt/alpha/target"]
	o := s.routeOrigin(route, codexServer, "synthetic")
	cache := o.cache
	// Hold the snapshot writer through both completions, including the
	// simulated tool result that needs the first turn's provenance.
	func() {
		cache.write.Lock()
		defer cache.write.Unlock()
		done := make(chan struct{})
		go func() {
			defer close(done)
			for _, id := range []string{"one", "two"} {
				r := originRecorder{origin: o, linked: true}
				r.observeLinked([]byte(`{"type":"response.output_item.done","item":{"type":"function_call","id":"`+id+`"}}`), false)
				if o.knows("id", "function_call", id) {
					t.Error("trusted unfinished item")
				}
				r.observeLinked([]byte(`{"type":"response.completed","response":{"status":"completed"}}`), true)
				if !o.knows("id", "function_call", id) {
					t.Error("next turn cannot see completed item")
				}
			}
		}()
		select {
		case <-done:
		case <-time.After(2 * time.Second):
			t.Fatal("disk sync blocked the next turn")
		}
	}()
	f.g.Close()
	restarted := origin{cache: loadOrigins(cache.path), key: o.key}
	for _, id := range []string{"one", "two"} {
		if !restarted.knows("id", "function_call", id) {
			t.Fatal("gateway shutdown lost a queued snapshot")
		}
	}
}
