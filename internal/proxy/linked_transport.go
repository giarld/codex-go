package proxy

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/coder/websocket"
)

const requireLogin = "请在「订阅账号」中登录该账号的 Codex，刷新模型并更新目录"

// An HTTP-only downstream can still benefit from a Codex WebSocket. Convert
// the frame stream to SSE without retrying a submitted generation.
func (n *Native) linkedHTTP(w http.ResponseWriter, r *http.Request, cfg *nativeRoutes, s *snapshot, slug string, raw *requestSpool, encoding string, started time.Time) {
	turn := cfg.rememberTurn(turnID(r.Header), imageOwner{slug: slug})
	l, ok := n.linkedRoute(s, slug)
	if !ok {
		fail(w, 403, requireLogin)
		return
	}
	src, err := decodedBody(raw.reader(), encoding)
	if err != nil {
		fail(w, 400, "关联请求无法解压")
		return
	}
	var body requestSpool
	defer body.close()
	err = l.body(src, &body, nil)
	src.Close()
	if err != nil {
		if errors.Is(err, errState) {
			failLinkedReplay(w, err)
			return
		}
		failRequest(w, err)
		return
	}
	ctx, cancel := context.WithCancel(r.Context())
	defer cancel()
	defer context.AfterFunc(cfg.lifetime, cancel)()
	timing := PlanTiming{PrepareMS: time.Since(started).Milliseconds(), BodyBytes: body.size}
	a, up, handshake, err := l.connect(ctx, r.Header, &timing)
	if rejectUpgrade(w, handshake, err) {
		return
	}
	if up != nil {
		defer up.CloseNow()
	}
	defer context.AfterFunc(a.Life, cancel)()
	if !l.current() || a.Life.Err() != nil {
		fail(w, 403, requireLogin)
		return
	}
	rec := &originRecorder{origin: l.source, linked: true, grantImage: cfg.imageGrant(turn, l.imageOwner(a))}
	if up != nil {
		l.socketToSSE(ctx, w, up, &body, timing, rec)
		return
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, codexServer+"/responses", body.reader())
	if err != nil {
		fail(w, 502, "无法构建 Codex 请求")
		return
	}
	req.ContentLength = body.size
	req.GetBody = nil
	req.Header = l.headers(r.Header, a, false)
	m := l.measure("HTTP", timing)
	defer l.finish(m)
	res, err := n.official.Transport.RoundTrip(req)
	if err != nil {
		fail(w, 502, "Codex HTTP 连接失败")
		return
	}
	m.quota.headers(res)
	if res.StatusCode == 401 {
		res.Body.Close()
		fail(w, 403, "关联账号的 Codex 登录已过期，请重新登录")
		return
	}
	normalizePlanStream(res)
	relayResponse(w, res, l.route, m, rec)
}

func (l linkedRoute) socketToSSE(ctx context.Context, w http.ResponseWriter, up *websocket.Conn, body *requestSpool, timing PlanTiming, rec *originRecorder) {
	src := body.reader()
	if _, err := io.CopyN(io.Discard, src, 1); err != nil {
		failRequest(w, errSpool)
		return
	}
	const prefix = `{"type":"response.create",`
	timing.BodyBytes += int64(len(prefix) - 1)
	m := l.measure("WebSocket", timing)
	defer l.finish(m)
	if sendFrame(ctx, up, io.MultiReader(strings.NewReader(prefix), src)) != nil {
		fail(w, 502, "Codex WebSocket 请求中断，未自动重发")
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	ctrl := http.NewResponseController(w)
	var buf bytes.Buffer
	for {
		kind, data, err := up.Read(ctx)
		if err != nil || kind != websocket.MessageText {
			panic(http.ErrAbortHandler)
		}
		terminal := m.observe(data, true)
		if linkedQuotaFrame(data) {
			continue
		}
		if !m.failed {
			rec.observeLinked(data, terminal)
		}
		data = restoreModel(data, l.route.Slug)
		buf.Reset()
		buf.WriteString("data: ")
		if json.Compact(&buf, data) != nil {
			panic(http.ErrAbortHandler)
		}
		buf.WriteString("\n\n")
		if _, err = w.Write(buf.Bytes()); err != nil || ctrl.Flush() != nil {
			return
		}
		if terminal {
			return
		}
	}
}

func (r *originRecorder) observeLinked(data []byte, terminal bool) string {
	if r.grantImage != nil || terminal || bytes.Contains(data, []byte("response.output_item.done")) || bytes.Contains(data, []byte(`\u`)) {
		return r.observe(data, true)
	}
	return ""
}

type linkedTurn struct {
	measure *measurement
	rec     originRecorder
}

// A socket is permanently bound to one published alias and one profile.
// The downstream may continue only a response completed on this connection.
type linkedStream struct {
	linkedRoute
	routes     *nativeRoutes
	owner      imageOwner
	headerTurn string
	setup      PlanTiming
	mu         sync.Mutex
	pending    []*linkedTurn
	previous   string
}

func (p *linkedStream) create(ctx context.Context, up *websocket.Conn, src io.Reader) error {
	started := time.Now()
	var clean requestSpool
	defer clean.close()
	var req nativeRequest
	if err := p.body(src, &clean, &req); err != nil {
		return err
	}
	if !p.current() {
		return errModel
	}
	p.mu.Lock()
	if len(p.pending) >= 64 {
		p.mu.Unlock()
		return errors.New("linked request queue full")
	}
	if req.previous != nil && *req.previous != p.previous {
		p.mu.Unlock()
		return errState
	}
	turn := &linkedTurn{rec: originRecorder{origin: p.source, linked: true}}
	if !req.warmup {
		reservation := p.routes.rememberSocketTurn(req, p.headerTurn, p.owner)
		turn.rec.grantImage = p.routes.imageGrant(reservation, p.owner)
		p.setup.PrepareMS = time.Since(started).Milliseconds()
		p.setup.Incremental = req.previous != nil
		p.setup.BodyBytes = clean.size
		turn.measure = p.measure("WebSocket", p.setup)
		p.setup = PlanTiming{Reused: true}
	}
	p.pending = append(p.pending, turn)
	p.mu.Unlock()
	return sendFrame(ctx, up, clean.reader())
}

func (p *linkedStream) observe(data []byte) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if len(p.pending) == 0 {
		return
	}
	turn := p.pending[0]
	m := turn.measure
	if m == nil {
		m = &measurement{}
	}
	terminal := m.observe(data, true)
	var completedID string
	if !m.failed {
		completedID = turn.rec.observeLinked(data, terminal)
	}
	if terminal {
		p.previous = completedID
		p.finish(turn.measure)
		p.pending = p.pending[1:]
	}
}

func (n *Native) linkedSocket(parent context.Context, w http.ResponseWriter, r *http.Request, slug string, cfg *nativeRoutes) {
	l, ok := n.linkedRoute(n.Gateway.active.Load(), slug)
	if !ok {
		fail(w, 403, requireLogin)
		return
	}
	ctx, cancel := context.WithCancel(parent)
	defer cancel()
	var timing PlanTiming
	a, up, handshake, err := l.connect(ctx, r.Header, &timing)
	if err == nil && up == nil && writeTransientUpgradeError(w, handshake) {
		return
	}
	if rejectUpgrade(w, handshake, err) {
		return
	}
	if up == nil {
		// Signal the client to issue HTTP instead. No response.create has been sent.
		fail(w, 426, "use HTTP Responses")
		return
	}
	defer up.CloseNow()
	defer context.AfterFunc(a.Life, cancel)()
	if a.Life.Err() != nil || !l.current() {
		fail(w, 403, requireLogin)
		return
	}
	down, err := websocket.Accept(w, r, nil)
	if err != nil {
		return
	}
	defer down.CloseNow()
	down.SetReadLimit(-1)
	p := linkedStream{linkedRoute: l, setup: timing, routes: cfg, owner: l.imageOwner(a), headerTurn: turnID(r.Header)}
	done := make(chan struct{})
	go func() {
		defer close(done)
		defer cancel()
		for {
			kind, b, err := up.Read(ctx)
			if err != nil || kind != websocket.MessageText {
				return
			}
			p.observe(b)
			if linkedQuotaFrame(b) {
				continue
			}
			if down.Write(ctx, kind, restoreModel(b, slug)) != nil {
				return
			}
		}
	}()
	for {
		kind, src, err := down.Reader(ctx)
		if err != nil || kind != websocket.MessageText {
			break
		}
		if err := p.create(ctx, up, src); err != nil {
			if errors.Is(err, errState) {
				_ = down.Close(websocket.StatusPolicyViolation, replayDiagnostic(err).code)
			}
			break
		}
	}
	cancel()
	<-done
	for _, turn := range p.pending {
		p.finish(turn.measure)
	}
}
