package proxy

import (
	"context"
	"encoding/json/jsontext"
	json "encoding/json/v2"
	"net/http"
	"regexp"
	"strings"
	"time"
)

// Image models don't identify the subscription: Codex sends the same model
// family and its primary credentials even when the turn used a linked alias.
var imageModel = regexp.MustCompile(`^gpt-image-[0-9][a-zA-Z0-9.-]*$`)

const imageTurnRequired = "subscription images require a current official Codex turn"

func metadataTurn(raw string) string {
	var meta struct {
		ID string `json:"turn_id"`
	}
	if json.Unmarshal([]byte(raw), &meta) != nil || len(meta.ID) > 128 || strings.TrimSpace(meta.ID) != meta.ID {
		return ""
	}
	return meta.ID
}

func turnID(h http.Header) string {
	if len(h.Values("X-Codex-Turn-Metadata")) != 1 {
		return ""
	}
	return metadataTurn(h.Get("X-Codex-Turn-Metadata"))
}

// A reused socket can carry many turns. Inspect only the two IDs, never
// copy the entire client_metadata into memory or send it to a linked login.
func (r *nativeRequest) readFrameTurn(d *jsontext.Decoder) error {
	if d.PeekKind() != '{' {
		r.invalidTurn = true
		return d.SkipValue()
	}
	if _, err := d.ReadToken(); err != nil {
		return err
	}
	for d.PeekKind() != '}' {
		k, err := d.ReadToken()
		if err != nil {
			return err
		}
		name := k.String()
		if name != "turn_id" && name != "x-codex-turn-metadata" {
			if err := d.SkipValue(); err != nil {
				return err
			}
			continue
		}
		if d.PeekKind() != '"' {
			r.invalidTurn = true
			if err := d.SkipValue(); err != nil {
				return err
			}
			continue
		}
		v, err := d.ReadToken()
		if err != nil {
			return err
		}
		id := v.String()
		if name == "x-codex-turn-metadata" {
			id = metadataTurn(id)
		}
		if id == "" || len(id) > 128 || strings.TrimSpace(id) != id {
			r.invalidTurn = true
		} else if r.turn != "" && r.turn != id {
			r.invalidTurn = true
			r.conflict = id
		} else {
			r.turn = id
		}
	}
	_, err := d.ReadToken()
	return err
}

func (r nativeRequest) socketTurn(header string) string {
	if r.warmup || r.invalidTurn {
		return ""
	}
	if r.turn != "" {
		return r.turn
	}
	return header
}

func (c *nativeRoutes) rememberSocketTurn(r nativeRequest, header string, owner imageOwner) *imageTurn {
	if r.invalidTurn && !r.warmup {
		// A malformed frame with no usable ID must revoke the legacy
		// handshake turn, never grant it or leave a previous login active.
		if r.turn == "" {
			r.turn = header
		}
		c.mu.Lock()
		defer c.mu.Unlock()
		for _, id := range []string{r.turn, r.conflict} {
			if id != "" {
				c.rememberTurnLocked(id, imageOwner{denied: true})
			}
		}
		return nil
	}
	return c.rememberTurn(r.socketTurn(header), owner)
}

// Zero owner is the primary login. A linked binding contains no token, raw
// account ID, credential or prompt. Session revocation survives token refresh.
type imageOwner struct {
	slug    string
	binding fingerprint
	revoked <-chan struct{}
	denied  bool
}

func (l linkedRoute) imageOwner(a CodexSession) imageOwner {
	return imageOwner{slug: l.route.Slug, binding: l.source.tag("images", "workspace", a.AccountID), revoked: a.Life.Done()}
}

type imageTurn struct {
	owner   imageOwner
	at      time.Time
	pending bool
}

const imageTurnTTL = 2 * time.Hour

// Reserve a linked alias before waiting for login or upstream I/O. A pending
// reservation blocks other aliases but cannot itself authorize an image.
func (c *nativeRoutes) rememberTurn(id string, owner imageOwner) *imageTurn {
	if id == "" {
		return nil
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.rememberTurnLocked(id, owner)
}

func (c *nativeRoutes) rememberTurnLocked(id string, owner imageOwner) *imageTurn {
	if c.imageTurns == nil {
		c.imageTurns = make(map[string]*imageTurn)
	}
	old, exists := c.imageTurns[id]
	if exists && time.Since(old.at) < imageTurnTTL {
		if old.owner.denied || owner.denied || old.owner.slug != owner.slug {
			owner = imageOwner{denied: true}
		} else if owner.slug != "" {
			// Tool continuations share their turn; do not suspend an active grant.
			return old
		}
	}
	if !exists && len(c.imageTurns) >= 256 {
		var oldest string
		for key, turn := range c.imageTurns {
			if oldest == "" || turn.at.Before(c.imageTurns[oldest].at) {
				oldest = key
			}
		}
		delete(c.imageTurns, oldest)
	}
	turn := &imageTurn{owner: owner, at: time.Now(), pending: owner.slug != ""}
	c.imageTurns[id] = turn
	if !turn.pending {
		return nil
	}
	return turn
}

// Activate only the reserved entry. Replacing it on conflict, expiry or
// eviction detaches old callbacks, so a late response cannot restore it.
func (c *nativeRoutes) imageGrant(turn *imageTurn, owner imageOwner) func() {
	if turn == nil {
		return nil
	}
	return func() {
		c.mu.Lock()
		defer c.mu.Unlock()
		if turn.owner.denied || time.Since(turn.at) >= imageTurnTTL {
			return
		}
		if turn.owner.slug != owner.slug || !turn.pending && turn.owner != owner {
			turn.owner = imageOwner{denied: true}
		} else {
			turn.owner = owner
		}
		turn.pending = false
		turn.at = time.Now()
	}
}

func (c *nativeRoutes) imageOwner(h http.Header) (imageOwner, bool) {
	id := h.Get("X-Codex-Image-Turn-Id")
	if id == "" || len(h.Values("X-Codex-Image-Turn-Id")) != 1 || id != turnID(h) {
		return imageOwner{}, false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	turn, ok := c.imageTurns[id]
	if !ok || turn.pending || turn.owner.denied || time.Since(turn.at) >= imageTurnTTL {
		return imageOwner{}, false
	}
	select {
	case <-turn.owner.revoked:
		return imageOwner{}, false
	default:
		return turn.owner, true
	}
}

// Linked edits may carry the original inline image, not a private file
// reference from the primary workspace. Scan keys while spooling the body.
func linkedImageField(name string, d *jsontext.Decoder) error {
	lower := strings.ToLower(name)
	if privateItemField(lower) {
		return errJSON
	}
	switch lower {
	case "file_id", "fileid", "image_id", "workspace_id", "client_metadata":
		return errJSON
	}
	switch d.PeekKind() {
	case '{', '[':
		open, err := d.ReadToken()
		if err != nil {
			return err
		}
		for d.PeekKind() != '}' && d.PeekKind() != ']' {
			key := ""
			if open.Kind() == '{' {
				k, err := d.ReadToken()
				if err != nil {
					return err
				}
				key = k.String()
			}
			if err := linkedImageField(key, d); err != nil {
				return err
			}
		}
		_, err = d.ReadToken()
		return err
	default:
		return d.SkipValue()
	}
}

func (n *Native) linkedImage(w http.ResponseWriter, r *http.Request, cfg *nativeRoutes, path string, owner imageOwner, raw *requestSpool) {
	if n.Codex == nil || !cfg.linked[owner.slug] {
		fail(w, 403, requireLogin)
		return
	}
	l, ok := n.linkedRoute(n.Gateway.active.Load(), owner.slug)
	if !ok {
		fail(w, 403, requireLogin)
		return
	}
	ctx, cancel := context.WithCancel(r.Context())
	defer cancel()
	defer context.AfterFunc(cfg.lifetime, cancel)()
	a, err := l.authorize(ctx, false)
	if err != nil || l.imageOwner(a) != owner || !l.current() {
		fail(w, 403, requireLogin)
		return
	}
	defer context.AfterFunc(a.Life, cancel)()
	if current, ok := cfg.imageOwner(r.Header); !ok || current != owner || n.routes.Load() != cfg || ctx.Err() != nil {
		fail(w, 403, imageTurnRequired)
		return
	}

	// Deliberately construct a new request, including the URL. No original
	// credential, query, cookies, routing hint, installation ID or trailers.
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "/v1"+path, raw.reader())
	if err != nil {
		fail(w, 502, "无法构建关联图片请求")
		return
	}
	req.ContentLength = raw.size
	req.GetBody = nil
	for _, key := range []string{"User-Agent", "Originator", "Version", "Accept", "Content-Encoding", "X-Client-Request-Id", "X-Codex-Image-Turn-Id", "X-Codex-Image-Request-Id", "X-Codex-Imagegen-Request-Id"} {
		if v := r.Header.Values(key); len(v) == 1 {
			req.Header.Set(key, v[0])
		}
	}
	metadata, _ := json.Marshal(map[string]string{"turn_id": req.Header.Get("X-Codex-Image-Turn-Id")})
	req.Header.Set("X-Codex-Turn-Metadata", string(metadata))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+a.Token)
	if a.AccountID != "" {
		req.Header.Set("ChatGPT-Account-ID", a.AccountID)
	}

	n.relayLinkedImage(w, req, l)
}

// ReverseProxy writes 1xx headers before ModifyResponse and trailers after
// the body. Keep its header map private and publish only final headers.
type linkedImageWriter struct {
	subscriptionWriter
	header http.Header
}

func (w *linkedImageWriter) Header() http.Header { return w.header }

func (w *linkedImageWriter) WriteHeader(status int) {
	if status < http.StatusOK {
		return
	}
	for _, key := range []string{"Content-Type", "Content-Length", "Content-Encoding", "X-Request-Id", "X-Codex-Imagegen-Request-Id"} {
		if v := w.header.Get(key); v != "" {
			w.ResponseWriter.Header().Set(key, v)
		}
	}
	w.subscriptionWriter.WriteHeader(status)
}

func (n *Native) relayLinkedImage(w http.ResponseWriter, req *http.Request, l linkedRoute) {
	// Reuse fixed-host rewriting and immediate flushing. Keep linked quota,
	// authentication errors and response cookies out of the primary client.
	proxy := *n.official
	status := http.StatusBadGateway
	proxy.ModifyResponse = func(res *http.Response) error {
		if res.StatusCode >= 400 {
			status = res.StatusCode
			if status == http.StatusUnauthorized {
				status = http.StatusForbidden
			}
			if retry := res.Header.Get("Retry-After"); retry != "" {
				w.Header().Set("Retry-After", retry)
			}
			return http.ErrNotSupported
		}
		if res.StatusCode < 200 || res.StatusCode >= 300 {
			return http.ErrNotSupported
		}
		return nil
	}
	proxy.ErrorHandler = func(w http.ResponseWriter, _ *http.Request, _ error) {
		fail(w, status, "关联订阅图片请求失败，未切换账号")
	}
	m := l.history.begin(l.route.ProviderID)
	m.image = true
	defer m.finish()
	writer := &linkedImageWriter{
		subscriptionWriter: subscriptionWriter{ResponseWriter: w, m: m},
		header:             make(http.Header),
	}
	proxy.ServeHTTP(writer, req)
	writer.complete()
}
