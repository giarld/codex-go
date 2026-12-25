package proxy

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"encoding/json/jsontext"
	"errors"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"codex-go/internal/config"
	"codex-go/internal/integration"
	"github.com/klauspost/compress/zstd"
)

// Native serves the opt-in mixed catalog. The authorization header of the
// native request is never used to authenticate a third-party request.
type Native struct {
	Gateway   *Gateway
	Codex     CodexBackend
	quotas    quotaBook
	routes    atomic.Pointer[nativeRoutes]
	official  *httputil.ReverseProxy
	transport *http.Transport
	sockets   chan struct{} // Idle WebSockets must not starve HTTP fallback.
	socketWG  sync.WaitGroup
}

type nativeRoutes struct {
	lifetime   context.Context
	cancel     context.CancelFunc
	prefix     string
	official   map[string]bool
	linked     map[string]bool
	mu         sync.Mutex
	lastWarm   time.Time
	imageTurns map[string]time.Time
}

// Codex's built-in image tool uses a separate model family that isn't
// advertised by the chat model catalog. Never match a provider/alias here.
var imageModel = regexp.MustCompile(`^gpt-image-[0-9][a-zA-Z0-9.-]*$`)

// The native tool sends its own model, so the Images request alone cannot
// distinguish a subscription turn from a third-party tool invocation.
func turnID(h http.Header) string {
	var meta struct {
		ID string `json:"turn_id"`
	}
	if len(h.Values("X-Codex-Turn-Metadata")) != 1 || json.Unmarshal([]byte(h.Get("X-Codex-Turn-Metadata")), &meta) != nil || len(meta.ID) > 128 {
		return ""
	}
	return meta.ID
}

// Retain only a bounded set of recent native turn IDs. No auth or prompts.
func (c *nativeRoutes) rememberTurn(id string, official bool) {
	if id == "" {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if !official {
		delete(c.imageTurns, id)
		return
	}
	if _, exists := c.imageTurns[id]; !exists && len(c.imageTurns) >= 256 {
		var oldest string
		for key, at := range c.imageTurns {
			if oldest == "" || at.Before(c.imageTurns[oldest]) {
				oldest = key
			}
		}
		delete(c.imageTurns, oldest)
	}
	c.imageTurns[id] = time.Now()
}

func (c *nativeRoutes) allowsImages(h http.Header) bool {
	id := h.Get("X-Codex-Image-Turn-Id")
	if id == "" || len(h.Values("X-Codex-Image-Turn-Id")) != 1 || id != turnID(h) {
		return false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	at, ok := c.imageTurns[id]
	return ok && time.Since(at) < 2*time.Hour
}

func NewNative(g *Gateway) *Native {
	tr := &http.Transport{DialContext: (&net.Dialer{Timeout: 10 * time.Second, KeepAlive: 30 * time.Second}).DialContext, ForceAttemptHTTP2: true, TLSHandshakeTimeout: 10 * time.Second, IdleConnTimeout: 90 * time.Second, ResponseHeaderTimeout: 10 * time.Minute, DisableCompression: true, MaxIdleConnsPerHost: 8}
	// Never use a provider's address or key on this transport. Even when
	// using a local tunnel, TLS terminates at the fixed official host.
	tr.Proxy = func(_ *http.Request) (*url.URL, error) {
		return config.SystemProxy("chatgpt.com", g.Config().Server.Port), nil
	}
	n := &Native{Gateway: g, transport: tr, sockets: make(chan struct{}, cap(g.slots))}
	n.official = &httputil.ReverseProxy{
		Transport: tr, FlushInterval: -1, ErrorLog: log.New(io.Discard, "", 0),
		Rewrite: func(pr *httputil.ProxyRequest) {
			// Only this constant destination can receive the original authentication.
			out := pr.Out
			out.URL.Scheme = "https"
			out.URL.Host = "chatgpt.com"
			out.Host = out.URL.Host
			out.URL.Path = "/backend-api/codex" + strings.TrimPrefix(pr.In.URL.Path, "/v1")
			out.URL.RawPath = ""
			if out.Method == http.MethodPost {
				out.Header.Set("Accept-Encoding", "identity")
			}
			for _, h := range []string{"Cookie", "X-Api-Key", "X-Gateway-Token", "Referer", "X-Original-URL", "X-Forwarded-Authorization"} {
				out.Header.Del(h)
			}
		},
		ModifyResponse: func(r *http.Response) error {
			r.Header.Del("Set-Cookie")
			if r.StatusCode >= 300 && r.StatusCode < 400 {
				return http.ErrNotSupported
			}
			return nil
		},
		ErrorHandler: func(w http.ResponseWriter, r *http.Request, err error) { fail(w, 502, "official upstream unavailable") },
	}
	return n
}
func (n *Native) Close() {
	n.Set(integration.Plan{})
	// http.Server.Shutdown does not drain hijacked connections. Account
	// for interrupted creates before the gateway flushes its history.
	n.socketWG.Wait()
	n.transport.CloseIdleConnections()
}
func (n *Native) Set(p integration.Plan) {
	var routes *nativeRoutes
	if p.Active && p.Prefix != "" {
		routes = &nativeRoutes{prefix: p.Prefix, official: make(map[string]bool), imageTurns: make(map[string]time.Time)}
		routes.lifetime, routes.cancel = context.WithCancel(context.Background())
		routes.linked = p.LinkedModels()
		for _, m := range p.Official {
			routes.official[m.Slug] = true
		}
	}
	if old := n.routes.Swap(routes); old != nil {
		old.cancel()
	}
	if routes != nil && len(routes.linked) != 0 {
		n.prepareLinked(routes)
	}
}

func (n *Native) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	g := n.Gateway
	if !strings.HasPrefix(r.URL.Path, "/native/") {
		g.ServeHTTP(w, r)
		return
	}
	cfg := n.routes.Load()
	if cfg == nil || r.Host != g.Addr() || r.URL.IsAbs() || r.URL.RawPath != "" || len(r.URL.Path) <= len(cfg.prefix) || r.URL.Path[len(cfg.prefix)] != '/' ||
		subtle.ConstantTimeCompare([]byte(r.URL.Path[:len(cfg.prefix)]), []byte(cfg.prefix)) != 1 || r.Header.Values("Origin") != nil || r.Header.Values("Sec-Fetch-Site") != nil {
		fail(w, 403, "native route disabled or denied")
		return
	}
	path := r.URL.Path[len(cfg.prefix):]
	if path == "/responses" && r.Method == "GET" && strings.EqualFold(r.Header.Get("Upgrade"), "websocket") {
		n.websocket(w, r, cfg)
		return
	}
	if r.Header.Get("Upgrade") != "" || len(r.Header.Values("Authorization")) != 1 || strings.TrimSpace(r.Header.Get("Authorization")) == "" {
		fail(w, 401, "native authorization required")
		return
	}
	r.URL.Path = "/v1" + path
	r.RequestURI = r.URL.RequestURI()
	w.Header().Set("Cache-Control", "no-store")
	imageRequest := path == "/images/generations" || path == "/images/edits"
	switch path {
	case "/models":
		if r.Method != "GET" {
			fail(w, 405, "GET required")
			return
		}
		// A native catalog read after a long idle period can get a head
		// start on the next login check without holding up the model list.
		n.prepareLinked(cfg)
		n.official.ServeHTTP(w, r)
		return
	case "/responses", "/responses/compact", "/images/generations", "/images/edits":
		if r.Method != "POST" {
			fail(w, 405, "POST required")
			return
		}
		if imageRequest && !cfg.allowsImages(r.Header) {
			fail(w, 403, "subscription images require a current official Codex turn")
			return
		}
	default:
		fail(w, 404, "unknown native endpoint")
		return
	}
	select {
	case g.slots <- struct{}{}:
		defer func() { <-g.slots }()
	default:
		fail(w, 503, "gateway busy")
		return
	}
	encoding := strings.ToLower(r.Header.Get("Content-Encoding"))
	if len(r.Header.Values("Content-Encoding")) > 1 || (encoding != "" && encoding != "identity" && encoding != "zstd") {
		fail(w, 415, "unsupported encoding")
		return
	}
	started := time.Now()
	var raw requestSpool
	defer raw.close()
	// Capture only the wire bytes. A large Zstd expansion is scanned, not
	// materialized. The full object must be validated before any outbound dial.
	plain, err := decodedBody(io.TeeReader(r.Body, &raw), encoding)
	if err != nil {
		fail(w, 500, "codex-go: 无法初始化 Zstd 解压器")
		return
	}
	src := &checkedReader{Reader: plain, ctx: r.Context()}
	request, err := nativeModel(src, false)
	plain.Close()
	switch {
	case raw.err != nil:
		fail(w, 507, errSpool.Error())
		return
	case errors.Is(src.err, zstd.ErrDecoderSizeExceeded), errors.Is(src.err, zstd.ErrWindowSizeExceeded):
		fail(w, 413, "codex-go: Zstd 解压窗口过大")
		return
	case encoding == "zstd" && (src.err != nil || raw.size == 0):
		fail(w, 400, "codex-go: Zstd 请求数据无效或不完整")
		return
	case src.err != nil:
		fail(w, 400, "codex-go: 读取原生请求失败")
		return
	case err != nil:
		fail(w, 400, err.Error())
		return
	}
	model := request.model
	if imageRequest && !imageModel.MatchString(model) {
		fail(w, 400, "official image model required")
		return
	}
	if path == "/responses" {
		cfg.rememberTurn(turnID(r.Header), cfg.official[model])
	}
	if imageRequest || cfg.official[model] {
		r.Body = io.NopCloser(raw.reader())
		r.ContentLength = raw.size
		r.GetBody = nil
		m := g.active.Load().history.begin(subscription)
		m.image = imageRequest
		defer m.finish()
		writer := &subscriptionWriter{ResponseWriter: w, m: m}
		n.official.ServeHTTP(writer, r)
		writer.complete()
		return
	}
	s := g.active.Load()
	if strings.HasPrefix(model, config.PlanPrefix) {
		if n.Codex == nil || !cfg.linked[model] {
			fail(w, 403, "关联模型未发布，请更新统一目录")
			return
		}
		if path != "/responses" {
			fail(w, 400, "关联订阅仅支持 Responses 模型推理，请新建会话或选回原生模型")
			return
		}
		n.linkedHTTP(w, r, cfg, s, model, &raw, encoding, started)
		return
	}
	route, ok := s.cfg.Routes[model]
	if !ok {
		fail(w, 400, "model not in catalog")
		return
	}
	// The model may be the last field. Only now can we check the history
	// against the selected third-party origin.
	plain, err = decodedBody(raw.reader(), encoding)
	if err != nil {
		fail(w, 500, "codex-go: 无法初始化 Zstd 解压器")
		return
	}
	var clean requestSpool
	defer clean.close()
	src = &checkedReader{Reader: plain, ctx: r.Context()}
	err = s.rewriteRequest(src, &clean, route)
	plain.Close()
	raw.close()
	if src.err != nil {
		failRequest(w, errSpool)
		return
	}
	if err != nil {
		failRequest(w, err)
		return
	}
	s.send(w, r.Context(), r.URL.Path, route, clean.reader(), clean.size)
}

func decodedBody(src io.Reader, encoding string) (io.ReadCloser, error) {
	if encoding != "zstd" {
		return io.NopCloser(src), nil
	}
	// Keep the decoder's window bound independent of total stream length.
	dec, err := zstd.NewReader(src, zstd.WithDecoderConcurrency(1), zstd.WithDecoderMaxMemory(zstd.MaxWindowSize))
	if err != nil {
		return nil, err
	}
	return dec.IOReadCloser(), nil
}

// Preserve transport/codec failures separately from malformed JSON.
type checkedReader struct {
	io.Reader
	ctx context.Context
	err error
}

func (r *checkedReader) Read(p []byte) (int, error) {
	// A compressed chunk may continue producing data long after disconnect.
	if err := r.ctx.Err(); err != nil {
		r.err = err
		return 0, err
	}
	n, err := r.Reader.Read(p)
	if err != nil && err != io.EOF {
		r.err = err
	}
	return n, err
}

type nativeRequest struct {
	model    string
	previous *string
	warmup   bool
}

// Scan the complete JSON before routing, including duplicate keys inside
// input, without making a second copy of the image-heavy history.
func nativeModel(src io.Reader, socket bool) (nativeRequest, error) {
	req, err := scanNative(src, socket, nil)
	if err == nil && req.model == "" {
		err = errModel
	}
	return req, err
}

// A linked socket already has a fixed destination. It can stage sanitized
// fields during the routing scan, even when model is the very last field.
func scanNative(src io.Reader, socket bool, field func(string, *jsontext.Decoder) error) (nativeRequest, error) {
	var req nativeRequest
	d := jsontext.NewDecoder(src)
	if tok, err := d.ReadToken(); err != nil || tok.Kind() != '{' {
		return req, errJSON
	}
	var kind string
	for d.PeekKind() != '}' {
		key, err := d.ReadToken()
		if err != nil || key.Kind() != '"' {
			return req, errJSON
		}
		name := key.String()
		if socket && name == "generate" {
			req.warmup = d.PeekKind() == 'f'
		}
		switch {
		case strings.EqualFold(name, "model"):
			if name != "model" {
				return req, errJSON
			}
			value, err := d.ReadToken()
			if err != nil || value.Kind() != '"' {
				return req, errModel
			}
			req.model = value.String()
		case socket && strings.EqualFold(name, "previous_response_id"):
			value, err := d.ReadToken()
			if err != nil || name != "previous_response_id" || (value.Kind() != '"' && value.Kind() != 'n') {
				return req, errJSON
			}
			if value.Kind() == '"' {
				req.previous = new(value.String())
			}
		case socket && strings.EqualFold(name, "type"):
			if name != "type" {
				return req, errJSON
			}
			value, err := d.ReadToken()
			if err != nil || value.Kind() != '"' {
				return req, errJSON
			}
			kind = value.String()
		case field != nil:
			if err := field(name, d); err != nil {
				return req, err
			}
		default:
			if err := d.SkipValue(); err != nil {
				return req, errJSON
			}
		}
	}
	if _, err := d.ReadToken(); err != nil {
		return req, errJSON
	}
	if _, err := d.ReadToken(); err != io.EOF || (socket && kind != "response.create") {
		return req, errJSON
	}
	return req, nil
}
