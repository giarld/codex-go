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
	if !ok {
		return
	}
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

// Whitelist transport metadata. In particular the main login, cookies,
// account/workspace headers and routing hint never reach the other account.
func (l linkedRoute) headers(input http.Header, a CodexSession, ws bool) http.Header {
	h := http.Header{}
	for _, k := range []string{"User-Agent", "Originator", "Version", "Session_id", "Conversation_id", "X-Client-Request-Id", "X-Codex-Beta-Features", "X-Codex-Subagent"} {
		if len(input.Values(k)) == 1 {
			h.Set(k, input.Get(k))
		}
	}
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

func (l linkedRoute) dial(ctx context.Context, h http.Header, a CodexSession) (*websocket.Conn, *http.Response) {
	client := &http.Client{Transport: l.n.official.Transport, Timeout: 12 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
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

// A refused upgrade authorizes HTTP fallback only before writing a create.
// Refresh an expired login at most once and only on the empty handshake.
func (l linkedRoute) connect(ctx context.Context, h http.Header) (CodexSession, *websocket.Conn, *http.Response, error) {
	a, err := l.authorize(ctx, false)
	if err != nil {
		return a, nil, nil, err
	}
	up, res := l.dial(ctx, h, a)
	if res != nil && res.StatusCode == http.StatusUnauthorized {
		a, err = l.authorize(ctx, true)
		if err != nil {
			return a, nil, nil, err
		}
		up, res = l.dial(ctx, h, a)
	}
	return a, up, res, nil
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
func (l linkedRoute) body(src io.Reader, out *requestSpool, ws, continuation bool) error {
	d := jsontext.NewDecoder(src)
	if t, err := d.ReadToken(); err != nil || t.Kind() != '{' {
		return errJSON
	}
	w := bufio.NewWriter(out)
	model, _ := json.Marshal(l.route.Model.ID)
	fmt.Fprintf(w, `{"model":%s,"store":false,"stream":true`, model)
	if ws {
		w.WriteString(`,"type":"response.create"`)
	}
	hasInput := false
	for d.PeekKind() != '}' {
		key, err := d.ReadToken()
		if err != nil || key.Kind() != '"' {
			return errJSON
		}
		k := key.String()
		switch k {
		case "input":
			w.WriteString(`,"input":`)
			var tools, reasoning bool
			if err := l.source.portableInput(d, w, &tools, &reasoning, replayOptions{linked: true, continuation: continuation}); err != nil {
				if errors.Is(err, errState) {
					return fmt.Errorf("%w，关联账号无法回放该历史，请新建会话", errState)
				}
				return err
			}
			hasInput = true
			continue
		case "instructions", "tools", "tool_choice", "parallel_tool_calls", "reasoning", "include", "text", "service_tier", "prompt_cache_key", "truncation", "max_output_tokens", "temperature", "top_p", "context_management":
		case "previous_response_id":
			if !continuation {
				if d.PeekKind() != 'n' {
					return errState
				}
				if err := d.SkipValue(); err != nil {
					return errJSON
				}
				continue
			}
		case "generate":
			if !ws {
				return errJSON
			}
		case "response_id", "prompt", "session_id", "conversation", "encrypted_content", "compaction":
			if d.PeekKind() != 'n' {
				return errState
			}
			if err := d.SkipValue(); err != nil {
				return errJSON
			}
			continue
		default:
			if err := d.SkipValue(); err != nil {
				return errJSON
			}
			continue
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
	}
	if _, err := d.ReadToken(); err != nil {
		return errJSON
	}
	if _, err := d.ReadToken(); err != io.EOF {
		return errJSON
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

func (l linkedRoute) measure(transport string) *measurement {
	m := l.history.begin(l.route.ProviderID)
	m.quota = &PlanQuota{StartedAt: m.start, Model: l.route.Model.ID, Transport: transport, Status: "unknown"}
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
