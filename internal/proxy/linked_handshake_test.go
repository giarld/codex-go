package proxy

import (
	"context"
	"crypto/tls"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"sync/atomic"
	"testing"
	"time"

	"codex-go/internal/config"
	"github.com/coder/websocket"
)

func TestLinkedStreamHeaders(t *testing.T) {
	const session = "01234567-0123-4567-89ab-0123456789ab"
	const thread = "11234567-0123-4567-89ab-0123456789ab"
	l := linkedRoute{route: config.Route{Model: config.Model{ID: "target"}}}
	input := make(http.Header)
	want := map[string]string{
		"Session-Id": session, "Thread-Id": thread, "X-Codex-Window-Id": thread + ":2",
		"X-Codex-Exclude":               "tools,usage.attribution",
		"X-Codex-Exclude-Stream-Fields": "delta.sequence_number,reasoning.added.encrypted_content",
	}
	for k, v := range want {
		input.Set(k, v)
	}
	for _, k := range []string{"Authorization", "ChatGPT-Account-ID", "X-Codex-Turn-State", "X-Codex-Installation-Id", "X-Codex-Turn-Metadata", "Cookie", "X-Codex-Routing-Hint"} {
		input.Set(k, "private")
	}
	for _, ws := range []bool{true, false} {
		h := l.headers(input, CodexSession{Token: "test", AccountID: "linked"}, ws)
		for k, v := range want {
			if h.Get(k) != v {
				t.Errorf("lost %s", k)
			}
		}
		for k := range h {
			if h.Get(k) == "private" {
				t.Errorf("forwarded %s", k)
			}
		}
		if h.Get("Authorization") != "Bearer test" || h.Get("ChatGPT-Account-ID") != "linked" || h.Get("X-Codex-Routing-Hint") != "model=target" {
			t.Fatal("wrong route or login")
		}
	}
	for _, bad := range []string{session + ":2", thread + ":text", thread + ":1:2", thread + ":1\n"} {
		input.Set("X-Codex-Window-Id", bad)
		if l.headers(input, CodexSession{}, true).Get("X-Codex-Window-Id") != "" {
			t.Fatal("invalid window")
		}
	}
	input.Set("X-Codex-Window-Id", thread+":2")
	input.Set("Session-Id", "not-a-thread")
	input.Add("Thread-Id", thread)
	input.Add("X-Codex-Exclude", "usage")
	input.Set("X-Codex-Exclude-Stream-Fields", "response.output_item.done")
	h := l.headers(input, CodexSession{}, true)
	for k := range want {
		if h.Get(k) != "" {
			t.Errorf("forwarded ambiguous or invalid %s", k)
		}
	}
}

type delayedLogin struct {
	*mockCodex
	ready      <-chan struct{}
	deny       bool
	authorized atomic.Bool
}

func (m *delayedLogin) Authorize(ctx context.Context, r config.Route, proof string, force bool) (CodexSession, error) {
	select {
	case <-ctx.Done():
		return CodexSession{}, ctx.Err()
	case <-m.ready:
	}
	if m.deny {
		return CodexSession{}, errors.New("synthetic denial")
	}
	m.authorized.Store(true)
	return m.mockCodex.Authorize(ctx, r, proof, force)
}

// Block authorization on the preconnect so a serialized implementation
// cannot pass. Never send HTTP until the simulated login check succeeds.
func TestLinkedOverlapTLS(t *testing.T) {
	for _, mode := range []string{"upgrade", "deny", "dial-failed", "cancel"} {
		t.Run(mode, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			route := config.Route{Slug: "chatgpt/alpha/target", ProviderID: "chatgpt/alpha", Model: config.Model{ID: "target"}}
			ready := make(chan struct{})
			login := &delayedLogin{mockCodex: &mockCodex{routes: map[string]config.Route{route.Slug: route}, life: ctx}, ready: ready, deny: mode == "deny"}
			var dials, requests atomic.Int32
			closed := make(chan struct{}, 1)
			srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				requests.Add(1)
				if !login.authorized.Load() || r.Host != "chatgpt.com" || r.URL.Path != "/backend-api/codex/responses" || r.Header.Get("Authorization") != "Bearer isolated-chatgpt/alpha" || r.ProtoMajor != 1 {
					t.Error("unexpected upgrade")
					return
				}
				c, err := websocket.Accept(w, r, nil)
				if err != nil {
					t.Error(err)
					return
				}
				defer c.CloseNow()
				kind, data, err := c.Read(ctx)
				if err != nil || c.Write(ctx, kind, data) != nil {
					t.Error("upgrade not usable")
				}
			}))
			srv.EnableHTTP2 = true
			srv.Config.ConnState = func(_ net.Conn, state http.ConnState) {
				if state == http.StateClosed {
					select {
					case closed <- struct{}{}:
					default:
					}
				}
			}
			srv.StartTLS()
			defer srv.Close()
			tr := srv.Client().Transport.(*http.Transport).Clone()
			tr.TLSClientConfig.ServerName = "example.com"
			tr.TLSClientConfig.VerifyConnection = func(_ tls.ConnectionState) error {
				select {
				case <-ready:
				default:
					close(ready)
				}
				return nil
			}
			tr.DialContext = func(ctx context.Context, network, addr string) (net.Conn, error) {
				attempt := dials.Add(1)
				if addr != "chatgpt.com:443" {
					t.Error("unexpected destination")
				}
				if mode == "dial-failed" && attempt == 1 {
					close(ready)
					return nil, errors.New("synthetic preconnect failure")
				}
				if mode == "cancel" {
					cancel()
					<-ctx.Done()
					return nil, ctx.Err()
				}
				return (&net.Dialer{}).DialContext(ctx, network, srv.Listener.Addr().String())
			}
			defer tr.CloseIdleConnections()
			n := &Native{Codex: login, transport: tr, official: &httputil.ReverseProxy{Transport: tr}}
			l := linkedRoute{n: n, route: route, proof: "proof-" + route.ProviderID}
			_, up, _, err := l.connect(ctx, nil, &PlanTiming{})
			if up != nil {
				defer up.CloseNow()
			}
			if mode == "cancel" {
				if !errors.Is(err, context.Canceled) || up != nil || dials.Load() != 1 || requests.Load() != 0 {
					t.Fatal("canceled preconnect was not abandoned", err)
				}
				return
			}
			wantDials := int32(1)
			if mode == "dial-failed" {
				wantDials++ // One normal dial, still just one upgrade.
			}
			if dials.Load() != wantDials || ctx.Err() != nil {
				t.Fatal("unexpected dial count or timeout", dials.Load(), err)
			}
			if login.deny {
				if up != nil || err == nil || requests.Load() != 0 {
					t.Fatal("unverified login sent an upgrade")
				}
				select {
				case <-closed:
				case <-ctx.Done():
					t.Fatal("unused TLS connection not closed")
				}
				return
			}
			if err != nil || up == nil || requests.Load() != 1 {
				t.Fatal("no upgrade", err)
			}
			if err = up.Write(ctx, websocket.MessageText, []byte("test")); err != nil {
				t.Fatal(err)
			}
			if _, b, err := up.Read(ctx); err != nil || string(b) != "test" {
				t.Fatal("socket did not survive setup", err)
			}
		})
	}
}
