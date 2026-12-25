// Package proxy implements the loopback-only Responses gateway.
package proxy

import (
	"bytes"
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"

	"codex-go/internal/catalog"
	"codex-go/internal/config"
)

const maxBody = 32 << 20

type snapshot struct {
	origins    *originCache
	cfg        *config.Config
	secrets    config.Secrets
	transports map[string]*config.Transport
	models     []byte
	history    *usageHistory
}

func prepare(path, token string) (*snapshot, error) {
	c, err := config.Load(path)
	if err != nil {
		return nil, err
	}
	return build(c, token, token != "")
}

func build(c *config.Config, token string, allowMissing bool) (*snapshot, error) {
	var secrets config.Secrets
	var err error
	if token == "" {
		secrets, err = c.Secrets()
	} else {
		secrets, err = c.Resolve(token, "", allowMissing)
	}
	if err != nil {
		return nil, err
	}
	b, err := catalog.Render(c)
	if err != nil {
		return nil, err
	}
	s := &snapshot{cfg: c, secrets: secrets, models: b, transports: make(map[string]*config.Transport)}
	for id, p := range c.Providers {
		if !p.Enabled {
			continue
		}
		s.transports[id], err = p.NewTransport(c.Server.Port, false)
		if err != nil {
			return nil, err
		}
	}
	return s, nil
}

type Gateway struct {
	path   string
	token  string
	active atomic.Pointer[snapshot]
	reload sync.Mutex
	slots  chan struct{}
	done   chan struct{}
	stop   sync.Once
}

func New(path string) (*Gateway, error) {
	return NewManaged(path, "")
}
func NewManaged(path, token string) (*Gateway, error) {
	c, err := config.Load(path)
	if err != nil {
		return nil, err
	}
	return NewManagedFromConfig(path, token, c)
}

// NewManagedFromConfig uses the same validated snapshot that the Web
// listener bound before unlocking local secrets.
func NewManagedFromConfig(path, token string, c *config.Config) (*Gateway, error) {
	s, err := build(c, token, token != "")
	if err != nil {
		return nil, err
	}
	g := &Gateway{path: path, token: token, slots: make(chan struct{}, 16), done: make(chan struct{})}
	s.origins = loadOrigins(path + ".origins")
	s.history = newHistory(path + ".usage.json")
	g.active.Store(s)
	return g, nil
}
func (g *Gateway) Addr() string          { return g.active.Load().cfg.Server.Addr() }
func (g *Gateway) Done() <-chan struct{} { return g.done }
func (g *Gateway) Close() {
	s := g.active.Load()
	s.closeIdle()
	s.origins.saves.Wait()
	s.history.close()
}
func (s *snapshot) closeIdle() {
	for _, tr := range s.transports {
		tr.CloseIdleConnections()
	}
}

func (g *Gateway) Reload() error {
	g.reload.Lock()
	defer g.reload.Unlock()
	s, err := prepare(g.path, g.token)
	if err != nil {
		return err
	}
	if s.cfg.Server.Addr() != g.Addr() {
		return errors.New("更改端口需重启")
	}
	s.origins = g.active.Load().origins
	s.history = g.active.Load().history
	g.active.Swap(s).closeIdle()
	return nil
}

func fail(w http.ResponseWriter, status int, msg string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]any{"error": map[string]string{"message": msg, "type": "gateway_error"}})
}

func authorized(r *http.Request, secret string) bool {
	return secret != "" && len(r.Header.Values("Authorization")) == 1 && subtle.ConstantTimeCompare([]byte(r.Header.Get("Authorization")), []byte("Bearer "+secret)) == 1
}

func (g *Gateway) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	s := g.active.Load()
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	if r.Host != s.cfg.Server.Addr() || r.URL.IsAbs() || r.Header.Values("Origin") != nil || r.Header.Values("Sec-Fetch-Site") != nil || r.Header.Values("ChatGPT-Account-ID") != nil {
		fail(w, 403, "loopback clients without account headers only")
		return
	}
	if r.URL.RawPath != "" || r.Header.Get("Upgrade") != "" {
		fail(w, 400, "unsupported path or transport")
		return
	}
	path := r.URL.Path
	if path == "/health" && r.Method == http.MethodGet {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"service":"codex-go","status":"ok"}`)
		return
	}
	if strings.HasPrefix(path, "/_control/") {
		if !authorized(r, s.secrets.Admin) {
			fail(w, 403, "control disabled or denied")
			return
		}
		if r.Method != http.MethodPost {
			fail(w, 405, "POST required")
			return
		}
		switch path {
		case "/_control/stats":
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(g.Stats())
			return
		case "/_control/reload":
			if err := g.Reload(); err != nil {
				fail(w, 409, "reload failed, previous configuration retained")
				return
			}
		case "/_control/stop":
			g.stop.Do(func() { close(g.done) })
		default:
			fail(w, 404, "unknown command")
			return
		}
		w.WriteHeader(http.StatusNoContent)
		return
	}
	if !authorized(r, s.secrets.Token) {
		fail(w, 401, "local gateway token required")
		return
	}
	if path == "/v1/models" && r.Method == http.MethodGet {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(s.models)
		return
	}
	if path != "/v1/responses" && path != "/v1/responses/compact" {
		fail(w, 404, "unknown endpoint")
		return
	}
	if r.Method != http.MethodPost {
		fail(w, 405, "POST required")
		return
	}
	if r.URL.RawQuery != "" {
		fail(w, 400, "unexpected query parameters")
		return
	}
	mt, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if mt != "application/json" || r.Header.Get("Content-Encoding") != "" {
		fail(w, 415, "uncompressed application/json required")
		return
	}
	select {
	case g.slots <- struct{}{}:
		defer func() { <-g.slots }()
	default:
		fail(w, 503, "gateway busy")
		return
	}
	s.forward(w, r)
}

func (s *snapshot) forward(w http.ResponseWriter, r *http.Request) {
	b, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxBody))
	if err != nil {
		var max *http.MaxBytesError
		if errors.As(err, &max) {
			fail(w, 413, "request too large")
		} else {
			fail(w, 400, "request read failed")
		}
		return
	}
	route, body, err := s.routeRequest(b)
	if err != nil {
		failRequest(w, err)
		return
	}
	s.send(w, r.Context(), r.URL.Path, route, bytes.NewReader(body), int64(len(body)))
}

func failRequest(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, errState):
		fail(w, 409, err.Error())
	case errors.Is(err, errSpool):
		fail(w, 507, errSpool.Error())
	default:
		fail(w, 400, err.Error())
	}
}

// Pass no native headers across the third-party boundary.
func (s *snapshot) send(w http.ResponseWriter, ctx context.Context, path string, route config.Route, body io.Reader, size int64) {
	p := s.cfg.Providers[route.ProviderID]
	if s.secrets.Keys[route.ProviderID] == "" {
		fail(w, 503, "provider key unavailable")
		return
	}
	measure := s.history.begin(route.ProviderID)
	defer measure.finish()
	target := strings.TrimRight(p.BaseURL, "/") + strings.TrimPrefix(path, "/v1")
	upstream, err := http.NewRequestWithContext(ctx, http.MethodPost, target, body)
	if err != nil {
		fail(w, 500, "invalid upstream")
		return
	}
	upstream.GetBody = nil
	upstream.ContentLength = size
	upstream.Header.Set("Authorization", "Bearer "+s.secrets.Keys[route.ProviderID])
	upstream.Header.Set("Content-Type", "application/json")
	upstream.Header.Set("Accept", "application/json, text/event-stream")
	upstream.Header.Set("User-Agent", "codex-go")
	res, err := s.transports[route.ProviderID].RoundTrip(upstream)
	if err != nil {
		fail(w, 502, "codex-go: 未收到上游 HTTP 响应，"+config.NetworkError(err).Error())
		return
	}
	relayResponse(w, res, route, measure, s.origin(route))
}

func relayResponse(w http.ResponseWriter, res *http.Response, route config.Route, measure *measurement, source origin) {
	defer res.Body.Close()
	measure.failed = res.StatusCode >= 400
	if res.StatusCode >= 300 && res.StatusCode < 400 || res.StatusCode < 200 || res.Header.Get("Content-Encoding") != "" {
		fail(w, 502, "unsupported upstream redirect, upgrade or encoding")
		return
	}
	for _, name := range []string{"Retry-After", "X-Request-Id", "X-Ratelimit-Remaining-Requests", "X-Ratelimit-Remaining-Tokens"} {
		if value := res.Header.Get(name); value != "" {
			w.Header().Set(name, value)
		}
	}
	kind, _, _ := mime.ParseMediaType(res.Header.Get("Content-Type"))
	recorder := originRecorder{origin: source, linked: measure.quota != nil}
	if kind == "text/event-stream" {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(res.StatusCode)
		if err := http.NewResponseController(w).Flush(); err != nil {
			return
		}
		if err := stream(w, res.Body, route.Slug, measure, &recorder); err != nil {
			measure.failed = true
			panic(http.ErrAbortHandler)
		}
		return
	}
	raw, err := io.ReadAll(io.LimitReader(res.Body, maxBody+1))
	if err != nil || len(raw) > maxBody {
		fail(w, 502, "upstream response incomplete or too large")
		return
	}
	if kind == "application/json" || json.Valid(raw) {
		w.Header().Set("Content-Type", "application/json")
		if res.StatusCode >= 400 && measure.quota != nil {
			measure.quota.observe(raw)
		}
		if res.StatusCode < 300 {
			measure.observe(raw, false)
			if !measure.failed {
				recorder.observe(raw, false)
				raw = restoreModel(raw, route.Slug)
			}
		}
	} else {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	}
	w.WriteHeader(res.StatusCode)
	_, err = w.Write(raw)
	measure.success = err == nil
}
