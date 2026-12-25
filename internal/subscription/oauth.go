package subscription

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"codex-go/internal/config"
	"github.com/coreos/go-oidc/v3/oidc"
	"golang.org/x/oauth2"
)

const dynamicClient = "dynamic_agent_client"
const planScope = "chatgpt.tokens.use.direct"

type attempt struct {
	id, state, nonce, verifier, client, name, accountID string
	until                                               time.Time
	running, done                                       bool
	err                                                 error
}

// LoginProgress is safe for the authenticated management UI. The one-time
// URL is only returned to the tab that explicitly requested a new attempt.
type LoginProgress struct {
	ID, Name, Stage string
	Error           string `json:",omitempty"`
}

type Login struct {
	LoginProgress
	URL string
}

var errAttempt = errors.New("登录已过期或取消，请重新发起")
var errIdentity = errors.New("无法核实登录身份或工作区，请重新授权")
var errInvalidGrant = errors.New("OpenAI 未接受本次授权码，可能已使用或过期。请重新授权")

func (m *Manager) Begin(id, name string) (Login, error) {
	m.login.Lock()
	defer m.login.Unlock()
	if p := m.pending; p != nil && !p.done && (p.running || time.Now().Before(p.until)) {
		return Login{}, errors.New("已有登录进行中，请完成授权或取消后重试")
	}
	return m.begin(id, name, dynamicClient)
}

// Retry never replays an authorization code. Rotate state, nonce and PKCE
// together, keeping any issued registration local to this attempt.
func (m *Manager) Retry(id string) (Login, error) {
	m.login.Lock()
	defer m.login.Unlock()
	p := m.pending
	if p == nil || id != p.id || p.running || p.done && p.err == nil {
		return Login{}, errAttempt
	}
	return m.begin(p.accountID, p.name, p.client)
}

func (m *Manager) begin(id, name, client string) (Login, error) {
	m.edit.Lock()
	defer m.edit.Unlock()
	if m.issue != "" {
		return Login{}, errStorage
	}
	if err := m.claim(); err != nil {
		return Login{}, err
	}
	v := *m.data.Load()
	var needsConsent bool
	p := &attempt{id: rand.Text(), state: rand.Text() + rand.Text(), nonce: rand.Text(), verifier: oauth2.GenerateVerifier(), until: time.Now().Add(5 * time.Minute), accountID: id, client: client, name: strings.TrimSpace(name)}
	if id != "" {
		a, err := v.get(id)
		if err != nil {
			return Login{}, err
		}
		p.client, p.name = a.Client, a.Name
		needsConsent = a.NeedsConsent
	} else if err := v.validName("", p.name); err != nil {
		return Login{}, err
	}
	if v.Host == "" {
		v.Host = hostID()
		if err := m.save(v); err != nil {
			return Login{}, err
		}
	}
	q := url.Values{
		"response_type": {"code"}, "redirect_uri": {m.callback}, "scope": {"openid profile email offline_access resource.invoke " + planScope},
		"resource": {resource}, "client_id": {p.client}, "ext_agent_host_id": {v.Host},
		"state": {p.state}, "nonce": {p.nonce}, "code_challenge_method": {"S256"}, "code_challenge": {oauth2.S256ChallengeFromVerifier(p.verifier)},
	}
	// Do not pass saved ID tokens through the browser or admin API.
	if p.client == dynamicClient {
		q.Set("agent_name_hint", "codex-go")
	} else if needsConsent {
		// Routine returning sign-ins skip the consent screen. Ask again
		// only when the user is explicitly restoring missing plan access.
		q.Set("prompt", "consent")
	}
	m.pending = p
	return Login{LoginProgress: p.progress(), URL: issuer + "/api/accounts/authorize?" + q.Encode()}, nil
}

func (p *attempt) progress() LoginProgress {
	v := LoginProgress{ID: p.id, Name: p.name, Stage: "waiting"}
	switch {
	case p.running:
		v.Stage = "verifying"
	case p.err != nil:
		v.Stage, v.Error = "failed", p.err.Error()
	case p.done:
		v.Stage = "saved"
	case time.Now().After(p.until):
		v.Stage, v.Error = "failed", "5 分钟内未收到 OpenAI 授权回调，请重新授权"
	}
	return v
}

// Only retain the last result in memory. A page reload must not hide an
// exchange failure or prevent the user from resuming a pending sign-in.
func (m *Manager) Progress() *LoginProgress {
	m.login.Lock()
	defer m.login.Unlock()
	if m.pending == nil {
		return nil
	}
	v := m.pending.progress()
	return &v
}

func (m *Manager) Cancel(id string) error {
	m.login.Lock()
	defer m.login.Unlock()
	p := m.pending
	if p == nil || id != p.id {
		return errAttempt
	}
	if p.running {
		return errors.New("正在核验授权，请稍候")
	}
	m.pending = nil
	return nil
}

// Consume exactly one callback. Invalid state cannot cancel a real login.
func (m *Manager) Complete(ctx context.Context, q url.Values) error {
	m.login.Lock()
	p := m.pending
	if p == nil || p.done || p.running || time.Now().After(p.until) || len(q["state"]) != 1 || subtle.ConstantTimeCompare([]byte(q.Get("state")), []byte(p.state)) != 1 {
		m.login.Unlock()
		return errAttempt
	}
	p.running = true
	m.login.Unlock()
	// Once a valid callback is consumed, closing the browser must not
	// interrupt the one-time exchange or discard a rotated credential.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 40*time.Second)
	defer cancel()
	err := m.exchange(ctx, p, q)
	m.login.Lock()
	p.running, p.done, p.err = false, true, err
	p.verifier, p.nonce, p.state = "", "", ""
	if err == nil {
		p.client, p.accountID, p.name = "", "", ""
	}
	m.login.Unlock()
	return err
}
func (m *Manager) exchange(ctx context.Context, p *attempt, q url.Values) error {
	if q.Has("error") {
		if q.Get("error") == "access_denied" {
			return errors.New("未获得授权（access_denied），请确认所选账号和工作区允许使用订阅")
		}
		return errors.New("OpenAI 在回调中返回授权错误，请重新授权")
	}
	if q.Has("iss") && (len(q["iss"]) != 1 || q.Get("iss") != issuer) {
		return errors.New("授权回调来源不匹配，已停止关联")
	}
	if len(q["code"]) != 1 || q.Get("code") == "" || len(q["client_id"]) > 1 {
		return errors.New("授权回调缺少授权码或包含重复参数，请重新授权")
	}
	client := q.Get("client_id")
	if p.client != dynamicClient {
		if q.Has("client_id") && client != p.client {
			return errIdentity
		}
		client = p.client
	}
	if client == "" || client == dynamicClient || len(client) > 512 {
		return errors.New("授权回调未提供有效的应用注册标识，请重新授权")
	}
	form := url.Values{"grant_type": {"authorization_code"}, "client_id": {client}, "code": {q.Get("code")}, "redirect_uri": {m.callback}, "code_verifier": {p.verifier}, "resource": {resource}}
	t, err := m.token(ctx, form)
	if err != nil {
		if errors.Is(err, errInvalidGrant) {
			p.client = client
		}
		return err
	}
	if t.ID == "" {
		return errors.New("OpenAI 未返回身份令牌，无法核实账号")
	}
	verifier := oidc.NewVerifier(issuer, m.keys, &oidc.Config{ClientID: client})
	id, err := verifier.Verify(ctx, t.ID)
	if err != nil || id.Subject == "" || id.Nonce != p.nonce {
		return errIdentity
	}
	var claims struct {
		Email      string
		Authorized string `json:"azp"`
	}
	if id.Claims(&claims) != nil || claims.Authorized != "" && claims.Authorized != client || len(id.Audience) > 1 && claims.Authorized == "" {
		return errIdentity
	}
	if id.AccessTokenHash != "" && (t.Access == "" || id.VerifyAccessToken(t.Access) != nil) {
		return errIdentity
	}

	m.edit.Lock()
	defer m.edit.Unlock()
	v := m.data.Load()
	var a account
	if p.accountID != "" {
		a, err = v.get(p.accountID)
		if err != nil || a.Subject != id.Subject || a.Client != client {
			return errIdentity
		}
	} else {
		if err = v.validName("", p.name); err != nil {
			return err
		}
		for _, prev := range v.Accounts {
			if prev.Client == client {
				return errors.New("此授权已存在，请在原记录上重新授权")
			}
		}
		a = account{View: View{ID: config.PlanPrefix + strings.ToLower(rand.Text()[:16]), Name: p.name}, Client: client, Subject: id.Subject, Proof: rand.Text() + rand.Text()}
	}
	if local, domain, ok := strings.Cut(claims.Email, "@"); ok && local != "" && len(claims.Email) < 256 {
		a.Hint = string([]rune(local)[:1]) + "***@" + domain
		a.VerifiedEmail = claims.Email
	}
	if !slices.Contains(strings.Fields(t.Scope), planScope) {
		a.clearGrant(errPermission)
	} else {
		a.update(t)
		models, err := m.models(ctx, a.Access)
		if err == nil {
			a.Models, a.Issue = models, ""
		} else {
			a.Issue = err.Error()
			a.Models = nil
		}
	}
	if p.accountID != "" {
		return m.saveGrant(a)
	}
	return m.replace(a)
}

type tokens struct {
	Access   string      `json:"access_token"`
	Refresh  string      `json:"refresh_token"`
	ID       string      `json:"id_token"`
	Type     string      `json:"token_type"`
	Lifetime json.Number `json:"expires_in"`
	expiry   time.Time
	Scope    string `json:"scope"`
}

func (a *account) update(t tokens) {
	a.Access, a.Refresh, a.Expiry = t.Access, t.Refresh, t.expiry
	a.NeedsConsent = false
}

// Error descriptions and unknown codes can contain secrets. Only use a
// recognized machine code or the HTTP status in messages shown to users.
func oauthErrorCode(data []byte) string {
	var result struct{ Error json.RawMessage }
	if json.Unmarshal(data, &result) != nil {
		return ""
	}
	var code string
	if json.Unmarshal(result.Error, &code) != nil {
		var detail struct{ Code string }
		if json.Unmarshal(result.Error, &detail) != nil {
			return ""
		}
		code = detail.Code
	}
	return code
}

func tokenError(status int, data []byte, refresh bool) error {
	if status >= 400 && status < 500 {
		switch code := oauthErrorCode(data); code {
		case "invalid_grant":
			if !refresh {
				return errInvalidGrant
			}
			return errLogin
		case "invalid_refresh_token", "token_expired", "refresh_token_expired", "refresh_token_invalidated", "refresh_token_reused":
			if refresh {
				return errLogin
			}
		case "invalid_client":
			return errors.New("OpenAI 未接受应用注册标识（invalid_client）")
		case "invalid_request", "invalid_scope", "invalid_target":
			return fmt.Errorf("OpenAI 拒绝令牌请求（%s）", code)
		}
	}
	switch status {
	case 403:
		return errors.New("OpenAI 拒绝令牌请求（HTTP 403），请检查网络及账号或工作区权限")
	case 429:
		return errors.New("OpenAI 授权请求过于频繁（HTTP 429），请稍后重试")
	}
	return fmt.Errorf("OpenAI 令牌请求失败（HTTP %d），请稍后重试", status)
}

func (m *Manager) token(ctx context.Context, form url.Values) (tokens, error) {
	status, data, err := m.request(ctx, issuer+"/api/accounts/oauth/token", form, "")
	if err != nil {
		return tokens{}, err
	}
	refresh := form.Get("grant_type") == "refresh_token"
	if status != 200 {
		return tokens{}, tokenError(status, data, refresh)
	}
	// Accept both a JSON integer and a string containing seconds. Bound our
	// local renewal interval, not the lifetime the issuer is allowed to give.
	var t tokens
	if json.Unmarshal(data, &t) != nil {
		return tokens{}, errors.New("OpenAI 令牌响应格式异常，无法解析授权结果")
	}
	if !refresh && !slices.Contains(strings.Fields(t.Scope), planScope) {
		// An identity-only grant need not include any renewable plan tokens.
		// exchange still verifies the ID token and discards all credentials.
		return t, nil
	}
	seconds, err := t.Lifetime.Int64()
	switch {
	case t.Access == "" || strings.ContainsAny(t.Access, " \r\n\t"):
		return tokens{}, errors.New("OpenAI 未返回有效的访问令牌，请重新授权")
	case !strings.EqualFold(t.Type, "Bearer"):
		return tokens{}, errors.New("OpenAI 未返回支持的令牌类型（Bearer）")
	case err != nil || seconds < 1:
		return tokens{}, errors.New("OpenAI 未返回有效的令牌期限（expires_in）")
	case refresh && t.Refresh == "":
		return tokens{}, errors.New("OpenAI 未返回续期凭据，请重新授权")
	}
	t.expiry = time.Now().Add(time.Duration(min(seconds, 86400)) * time.Second)
	return t, nil
}
func (m *Manager) request(ctx context.Context, endpoint string, form url.Values, access string) (int, []byte, error) {
	ctx, cancel := context.WithTimeout(ctx, 12*time.Second)
	defer cancel()
	var body io.Reader
	method := http.MethodGet
	if form != nil {
		body = strings.NewReader(form.Encode())
		method = http.MethodPost
	}
	r, err := http.NewRequestWithContext(ctx, method, endpoint, body)
	if err != nil {
		return 0, nil, errNetwork
	}
	if form != nil {
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	}
	if access != "" {
		r.Header.Set("Authorization", "Bearer "+access)
	}
	r.Header.Set("User-Agent", "codex-go")
	r.Header.Set("Accept", "application/json")
	res, err := m.http.Do(r)
	if err != nil {
		return 0, nil, errNetwork
	}
	defer res.Body.Close()
	data, err := io.ReadAll(io.LimitReader(res.Body, 4<<20+1))
	if err != nil || len(data) > 4<<20 || res.StatusCode >= 300 && res.StatusCode < 400 {
		return res.StatusCode, nil, errNetwork
	}
	return res.StatusCode, data, nil
}
