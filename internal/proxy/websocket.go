package proxy

import (
	"context"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/coder/websocket"
)

// A routing hint lets us decline non-official connections before the client
// sends input. It is not authority to forward arbitrary messages on the socket.
func (n *Native) websocket(w http.ResponseWriter, r *http.Request, cfg *nativeRoutes) {
	// Codex treats 426 as a session-wide opt-out. Reserve it for unsupported
	// upgrades so transient failures can use the client's retry and cooldown.
	fallback := func() { fail(w, http.StatusUpgradeRequired, "use HTTP Responses") }
	hint, tier, extra := strings.Cut(r.Header.Get("X-Codex-Routing-Hint"), ";")
	model, ok := strings.CutPrefix(hint, "model=")
	linked := n.Codex != nil && cfg.linked[model] && !cfg.official[model]
	if !ok || model == "" || (!cfg.official[model] && !linked) || len(r.Header.Values("X-Codex-Routing-Hint")) != 1 ||
		(extra && (!strings.HasPrefix(tier, "tier=") || strings.Contains(tier, ";"))) {
		fallback()
		return
	}
	if len(r.Header.Values("Authorization")) != 1 || strings.TrimSpace(r.Header.Get("Authorization")) == "" {
		fail(w, 401, "native authorization required")
		return
	}
	if r.ContentLength != 0 || r.URL.RawQuery != "" || r.Header.Get("Sec-WebSocket-Version") != "13" || r.Header.Get("Sec-WebSocket-Key") == "" {
		fallback()
		return
	}
	select {
	case n.sockets <- struct{}{}:
		defer func() { <-n.sockets }()
	default:
		fail(w, http.StatusServiceUnavailable, "gateway busy")
		return
	}
	n.socketWG.Add(1)
	defer n.socketWG.Done()

	ctx, cancel := context.WithCancel(r.Context())
	defer cancel()
	stop := context.AfterFunc(cfg.lifetime, cancel)
	defer stop()
	if linked {
		n.linkedSocket(ctx, w, r, model, cfg)
		return
	}
	// Construct a fresh handshake. Never follow redirects or forward cookies,
	// local gateway keys or client WebSocket negotiation headers.
	headers := make(http.Header)
	for key, values := range r.Header {
		lower := strings.ToLower(key)
		if strings.HasPrefix(lower, "x-codex-") || strings.HasPrefix(lower, "x-openai-") ||
			strings.HasPrefix(lower, "openai-") || strings.HasPrefix(lower, "chatgpt-") {
			headers[key] = values
		}
	}
	for _, key := range []string{"Authorization", "User-Agent", "Originator", "Version", "Session_id", "Conversation_id", "X-Client-Request-Id", "Traceparent", "Tracestate"} {
		if v := r.Header.Values(key); len(v) > 0 {
			headers[key] = v
		}
	}
	client := &http.Client{Transport: n.official.Transport, Timeout: 20 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	up, res, err := websocket.Dial(ctx, "wss://chatgpt.com/backend-api/codex/responses", &websocket.DialOptions{HTTPClient: client, HTTPHeader: headers})
	if err != nil {
		if !writeTransientUpgradeError(w, res) {
			fallback()
		}
		return
	}
	defer up.CloseNow()
	for key, values := range res.Header {
		if strings.HasPrefix(strings.ToLower(key), "x-") || strings.HasPrefix(strings.ToLower(key), "openai-") {
			w.Header()[key] = values
		}
	}
	down, err := websocket.Accept(w, r, nil)
	if err != nil {
		return
	}
	defer down.CloseNow()
	up.SetReadLimit(maxBody)
	down.SetReadLimit(-1) // Reader streams each message into a bounded-memory spool.
	usage := &socketUsage{history: n.Gateway.active.Load().history}
	done := make(chan struct{})
	go func() {
		defer close(done)
		defer cancel()
		for {
			kind, b, err := up.Read(ctx)
			if err != nil {
				return
			}
			if kind == websocket.MessageText && hasStats(b) {
				usage.observe(b)
			}
			if down.Write(ctx, kind, b) != nil {
				return
			}
		}
	}()
	for {
		kind, src, err := down.Reader(ctx)
		if err != nil || kind != websocket.MessageText {
			break
		}
		if !relayCreate(ctx, src, up, model, cfg, r.Header, usage) {
			break
		}
	}
	cancel()
	<-done
	usage.close()
}

// A transient handshake failure should not disable WebSocket for the session.
func writeTransientUpgradeError(w http.ResponseWriter, res *http.Response) bool {
	if res != nil {
		code := res.StatusCode
		if code < 500 && code != http.StatusRequestTimeout && code != http.StatusTooManyRequests {
			return false
		}
		if delay := res.Header.Get("Retry-After"); delay != "" {
			w.Header().Set("Retry-After", delay)
		}
	}
	fail(w, http.StatusServiceUnavailable, "official WebSocket temporarily unavailable")
	return true
}

func relayCreate(ctx context.Context, src io.Reader, up *websocket.Conn, model string, cfg *nativeRoutes, headers http.Header, usage *socketUsage) bool {
	var raw requestSpool
	defer raw.close()
	req, ok := officialCreate(io.TeeReader(src, &raw), model)
	if !ok || raw.err != nil {
		return false
	}
	dst, err := up.Writer(ctx, websocket.MessageText)
	if err != nil {
		return false
	}
	if _, err := io.Copy(dst, raw.reader()); err != nil {
		// The caller will close the connection. Do not finalize a partial message.
		return false
	}
	// Register before sending the final frame: a reply can race Close.
	cfg.rememberSocketTurn(req, turnID(headers), imageOwner{})
	usage.begin(req.warmup)
	return dst.Close() == nil
}

func officialCreate(src io.Reader, model string) (nativeRequest, bool) {
	req, err := nativeModel(src, true)
	return req, err == nil && req.model == model
}

// A connection can serve many turns. Pair create messages with terminal
// events in order, including an uncounted slot for generate:false preheats.
type socketUsage struct {
	mu      sync.Mutex
	history *usageHistory
	pending []*measurement
}

func (s *socketUsage) begin(warmup bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	// Bound state even if the peer never sends terminal events.
	if len(s.pending) == 64 {
		s.finishFirst()
	}
	m := &measurement{}
	if !warmup {
		m = s.history.begin(subscription)
	}
	s.pending = append(s.pending, m)
}

func (s *socketUsage) observe(data []byte) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.pending) > 0 && s.pending[0].observe(data, true) {
		s.finishFirst()
	}
}

func (s *socketUsage) finishFirst() {
	m := s.pending[0]
	s.pending = s.pending[1:]
	if m.history != nil {
		m.finish()
	}
}

// Both relay directions have stopped. Unfinished creates count as errors.
func (s *socketUsage) close() {
	for len(s.pending) > 0 {
		s.finishFirst()
	}
}
