package proxy

import (
	"bufio"
	"context"
	"encoding/json"
	"encoding/json/jsontext"
	"errors"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"strings"
	"time"

	"codex-go/internal/config"
	"github.com/coder/websocket"
)

const codexServer = "https://chatgpt.com/backend-api/codex"
const codexSocket = "wss://chatgpt.com/backend-api/codex/responses"

// CodexSession is used only on the fixed Codex transport. It must never
// enter provider configuration, error responses, or the management API.
type CodexSession struct {
	Token     string          `json:"-"`
	AccountID string          `json:"-"`
	Life      context.Context `json:"-"`
}
type CodexBackend interface {
	LookupCodex(string) (config.Route, string, bool)
	Authorize(context.Context, config.Route, string, bool) (CodexSession, error)
}

// Only a confirmed publication with one unambiguous profile can anticipate
// which login to prepare. Never fan out to all logins or open an upstream.
func (n *Native) prepareLinked(routes *nativeRoutes) {
	backend, ok := n.Codex.(interface {
		Prewarm(context.Context, config.Route, string)
	})
	if !ok || len(routes.linked) == 0 {
		return
	}
	// The publication may outlive its short-lived worker. Do not turn a
	// burst of model list reads into repeated preparations on a broken login.
	routes.mu.Lock()
	if time.Since(routes.lastWarm) < time.Minute {
		routes.mu.Unlock()
		return
	}
	routes.lastWarm = time.Now()
	routes.mu.Unlock()
	var id string
	for slug := range routes.linked {
		profile, _, found := strings.Cut(strings.TrimPrefix(slug, config.PlanPrefix), "/")
		if !found || profile == "" || (id != "" && id != config.PlanPrefix+profile) {
			return
		}
		id = config.PlanPrefix + profile
	}
	for slug := range routes.linked {
		r, key, ok := n.Codex.LookupCodex(slug)
		if ok && key != "" && r.ProviderID == id && r.Slug == slug && id+"/"+r.Model.ID == slug {
			go backend.Prewarm(routes.lifetime, r, key)
			return
		}
	}
}

type linkedRoute struct {
	n       *Native
	route   config.Route
	proof   string
	source  origin
	history *usageHistory
}

func (n *Native) linkedRoute(s *snapshot, slug string) (linkedRoute, bool) {
	r, key, ok := n.Codex.LookupCodex(slug)
	if !ok || key == "" || r.Slug != slug || r.ProviderID+"/"+r.Model.ID != slug || !strings.HasPrefix(r.ProviderID, config.PlanPrefix) {
		return linkedRoute{}, false
	}
	return linkedRoute{n, r, key, s.routeOrigin(r, codexServer, key), s.history}, true
}

func (l linkedRoute) current() bool {
	r, k, ok := l.n.Codex.LookupCodex(l.route.Slug)
	return ok && k == l.proof && r.ProviderID == l.route.ProviderID && r.Model.ID == l.route.Model.ID
}

var linkedThreadID = regexp.MustCompile(`^[a-fA-F0-9]{8}(-[a-fA-F0-9]{4}){3}-[a-fA-F0-9]{12}$`)
var linkedWindowNumber = regexp.MustCompile(`^[0-9]{1,10}$`)

// Current Codex uses hyphenated conversation IDs, not the older Session_id.
// A child thread may share its parent's session but has its own window. Keep
// this narrow: neither the installation ID nor the raw turn metadata belongs
// to the linked login. Only honor the client's known response reductions;
// arbitrary exclusions could remove usage or completed tool provenance.
func linkedStreamHeaders(h, input http.Header) {
	for _, key := range []string{"Session-Id", "Thread-Id"} {
		if v := input.Values(key); len(v) == 1 && linkedThreadID.MatchString(v[0]) {
			h.Set(key, v[0])
		}
	}
	if v := input.Values("X-Codex-Window-Id"); len(v) == 1 {
		thread, number, ok := strings.Cut(v[0], ":")
		if ok && thread != "" && thread == h.Get("Thread-Id") && linkedWindowNumber.MatchString(number) {
			h.Set("X-Codex-Window-Id", v[0])
		}
	}
	for key, want := range map[string]string{
		"X-Codex-Exclude":               "tools,usage.attribution",
		"X-Codex-Exclude-Stream-Fields": "delta.sequence_number,reasoning.added.encrypted_content",
	} {
		if v := input.Values(key); len(v) == 1 && v[0] == want {
			h.Set(key, want)
		}
	}
}

// Whitelist transport metadata. In particular the main login, cookies,
// account/workspace headers and routing hint never reach the other account.
func (l linkedRoute) headers(input http.Header, a CodexSession, ws bool) http.Header {
	h := http.Header{}
	for _, k := range []string{"User-Agent", "Originator", "Version", "Session_id", "Conversation_id", "X-Client-Request-Id", "X-Codex-Beta-Features", "X-Codex-Subagent"} {
		if len(input.Values(k)) == 1 {
			h.Set(k, input.Get(k))
		}
	}
	linkedStreamHeaders(h, input)
	h.Set("Authorization", "Bearer "+a.Token)
	if a.AccountID != "" {
		h.Set("ChatGPT-Account-ID", a.AccountID)
	}
	h.Set("X-Codex-Routing-Hint", "model="+l.route.Model.ID)
	if ws {
		h.Set("OpenAI-Beta", "responses_websockets=2026-02-06")
	} else {
		h.Set("Content-Type", "application/json")
		h.Set("Accept", "text/event-stream")
		h.Set("Accept-Encoding", "identity")
	}
	return h
}

func (l linkedRoute) authorize(ctx context.Context, force bool) (CodexSession, error) {
	a, err := l.n.Codex.Authorize(ctx, l.route, l.proof, force)
	if err != nil {
		return CodexSession{}, err
	}
	if a.Token == "" || a.Life == nil || a.Life.Err() != nil {
		return CodexSession{}, errors.New("Codex 登录已失效，请重新登录此订阅")
	}
	return a, nil
}

const linkedHandshakeTimeout = 12 * time.Second

func (l linkedRoute) dial(ctx context.Context, h http.Header, a CodexSession, tr http.RoundTripper) (*websocket.Conn, *http.Response) {
	client := &http.Client{Transport: tr, Timeout: linkedHandshakeTimeout, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	up, res, err := websocket.Dial(ctx, codexSocket, &websocket.DialOptions{
		HTTPClient: client, HTTPHeader: l.headers(h, a, true),
		// Even incremental turns repeat tool definitions. Negotiate compression
		// independently upstream, without retaining a dictionary across turns.
		CompressionMode: websocket.CompressionNoContextTakeover,
	})
	if err != nil {
		if res != nil && res.Body != nil {
			res.Body.Close()
		}
		return nil, res
	}
	up.SetReadLimit(maxBody)
	return up, res
}

// A real request can spend seconds starting the login worker. Overlap just
// the fixed-host TCP/TLS setup with that wait, not the authenticated upgrade.
// No background pool: each connection belongs to this one request. Keep the
// native transport's proxy and certificate checks, but require HTTP/1 Upgrade.
func (l linkedRoute) openSocket(ctx context.Context, h http.Header, force bool, timing *PlanTiming) (CodexSession, *websocket.Conn, *http.Response, error) {
	tr := l.n.official.Transport
	var early *http.ClientConn
	var timer *time.Timer
	var ready chan struct{}
	setupCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	// A cached login takes the normal pooled path. Never bypass a custom
	// RoundTripper, or start a speculative connection for a 401 refresh.
	if !force && l.n.transport != nil && tr == l.n.transport {
		ready = make(chan struct{})
		timer = time.AfterFunc(25*time.Millisecond, func() {
			defer close(ready)
			dialCtx, stop := context.WithTimeout(setupCtx, linkedHandshakeTimeout)
			defer stop()
			t := l.n.transport.Clone()
			t.Protocols = new(http.Protocols)
			t.Protocols.SetHTTP1(true)
			if t.TLSClientConfig != nil {
				// Clone may copy the shared transport's HTTP/2 ALPN list.
				t.TLSClientConfig.NextProtos = []string{"http/1.1"}
			}
			early, _ = t.NewClientConn(dialCtx, "https", "chatgpt.com:443")
		})
	}
	start := time.Now()
	a, err := l.authorize(ctx, force)
	timing.AuthMS += time.Since(start).Milliseconds()
	start = time.Now()
	deadline := start.Add(linkedHandshakeTimeout)
	if err == nil {
		defer context.AfterFunc(a.Life, cancel)()
	} else {
		cancel()
	}
	if timer != nil && !timer.Stop() {
		<-ready
	}
	if err == nil && (setupCtx.Err() != nil || a.Life.Err() != nil || !l.current()) {
		err = errors.New(requireLogin)
	}
	if err != nil {
		if early != nil {
			early.Close()
		}
		return a, nil, nil, err
	}
	if early != nil {
		if early.Err() == nil {
			tr = early
		} else {
			early.Close()
			early = nil
		}
	}
	// A failed or stale preconnect can still use the normal dial, but never
	// add a second handshake budget or retry an upgrade already sent.
	handshakeCtx, stop := context.WithDeadline(setupCtx, deadline)
	defer stop()
	up, res := l.dial(handshakeCtx, h, a, tr)
	if early != nil && up == nil {
		early.Close() // On 101 the WebSocket owns the upgraded connection.
	}
	// Count only setup still on the critical path after authorization.
	timing.HandshakeMS += time.Since(start).Milliseconds()
	return a, up, res, nil
}

// A refused upgrade authorizes HTTP fallback only before writing a create.
// Refresh an expired login at most once and only on the empty handshake.
func (l linkedRoute) connect(ctx context.Context, h http.Header, timing *PlanTiming) (CodexSession, *websocket.Conn, *http.Response, error) {
	for force := false; ; force = true {
		a, up, res, err := l.openSocket(ctx, h, force, timing)
		if err != nil {
			return a, nil, nil, err
		}
		if force || res == nil || res.StatusCode != http.StatusUnauthorized {
			return a, up, res, nil
		}
	}
}

func rejectUpgrade(w http.ResponseWriter, res *http.Response, err error) bool {
	if err != nil {
		fail(w, 403, err.Error())
		return true
	}
	if res == nil {
		return false
	}
	switch res.StatusCode {
	case 101, 400, 404, 405, 426, 500, 501, 502, 503, 504:
		return false
	case 401, 403:
		fail(w, 403, "关联 Codex 授权已失效或工作区无权限，请重新登录")
	case 429:
		fail(w, 429, "关联 Codex 请求受限，请刷新该账号额度")
	default:
		fail(w, 502, "关联 Codex 升级连接失败")
	}
	return true
}

// Stage and validate the entire request before it can be sent. Tool schemas
// remain native. Never import top-level private client/account metadata.
func (l linkedRoute) body(src io.Reader, out *requestSpool, socket *nativeRequest) error {
	w := bufio.NewWriter(out)
	model, _ := json.Marshal(l.route.Model.ID)
	fmt.Fprintf(w, `{"model":%s,"store":false,"stream":true`, model)
	replay := replayState{linked: true, socket: socket != nil}
	if socket != nil {
		w.WriteString(`,"type":"response.create"`)
	}
	hasInput := false
	req, err := scanNative(src, socket != nil, func(k string, d *jsontext.Decoder) error {
		switch k {
		case "input":
			w.WriteString(`,"input":`)
			if err := l.source.portableInput(d, w, &replay); err != nil {
				if errors.Is(err, errState) {
					return fmt.Errorf("%w，关联账号无法回放该历史，请新建会话", errState)
				}
				return err
			}
			hasInput = true
			return nil
		case "instructions", "tools", "tool_choice", "parallel_tool_calls", "reasoning", "include", "text", "service_tier", "prompt_cache_key", "truncation", "max_output_tokens", "temperature", "top_p", "context_management":
		case "generate":
			if socket == nil {
				return errJSON
			}
		case "previous_response_id", "response_id", "prompt", "session_id", "conversation", "encrypted_content", "compaction":
			if d.PeekKind() != 'n' {
				return errState
			}
			fallthrough
		default:
			if err := d.SkipValue(); err != nil {
				return errJSON
			}
			return nil
		}
		v, err := d.ReadValue()
		if err != nil {
			return errJSON
		}
		if k == "tools" {
			v, err = linkedTools(v)
			if err != nil {
				return err
			}
		}
		fmt.Fprintf(w, `,"%s":`, k)
		if _, err = w.Write(v); err != nil {
			return errSpool
		}
		return nil
	})
	if err != nil {
		return err
	}
	if socket != nil {
		if req.model == "" || req.model != l.route.Slug {
			return errModel
		}
		if req.previous != nil {
			if *req.previous == "" {
				return errState
			}
			id, _ := json.Marshal(*req.previous)
			fmt.Fprintf(w, `,"previous_response_id":%s`, id)
		} else if replay.needsPrevious {
			return errState
		}
		*socket = req
	}
	if !hasInput {
		w.WriteString(`,"input":[]`)
	}
	w.WriteByte('}')
	if w.Flush() != nil || out.err != nil {
		return errSpool
	}
	return nil
}

func (l linkedRoute) measure(transport string, timing PlanTiming) *measurement {
	m := l.history.begin(l.route.ProviderID)
	m.quota = &PlanQuota{StartedAt: m.start, Model: l.route.Model.ID, Transport: transport, Status: "unknown", Timing: &timing}
	return m
}

func (l linkedRoute) finish(m *measurement) {
	if m == nil {
		return
	}
	if m.failed && m.quota.Status == "available" {
		m.quota.Status = "unknown"
	}
	if l.current() {
		timing := m.quota.Timing
		timing.TotalMS = time.Since(m.start).Milliseconds()
		if m.counts.Reported != 0 {
			timing.InputTokens = new(m.counts.Input)
			timing.OutputTokens = new(m.counts.Output)
		}
		if m.counts.CacheReports != 0 {
			timing.CachedTokens = new(m.counts.Cached)
		}
		l.n.recordQuota(l.route.ProviderID, *m.quota)
	}
	m.finish()
}

func sendFrame(ctx context.Context, up *websocket.Conn, body io.Reader) error {
	w, err := up.Writer(ctx, websocket.MessageText)
	if err != nil {
		return err
	}
	// The first Write determines compression for the whole message. Buffer
	// the short response.create prefix added for HTTP clients with the body.
	buf := bufio.NewWriter(w)
	if _, err = io.Copy(buf, body); err != nil {
		return err
	}
	if err = buf.Flush(); err != nil {
		return err
	}
	return w.Close()
}
