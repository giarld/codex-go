// Package subscription manages separately authorized ChatGPT plans. It never
// imports native client credentials or inserts secrets into provider config.
package subscription

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode"
	"unicode/utf8"

	"codex-go/internal/config"
	"codex-go/internal/filelock"
	"codex-go/internal/secure"
	"github.com/coreos/go-oidc/v3/oidc"
)

const (
	resource   = "https://api.openai.com/v1"
	issuer     = "https://auth.openai.com"
	vaultScope = "subscriptions/v1/" + resource
	vaultLimit = 16 << 20
)

var (
	errStorage    = errors.New("无法读写本机加密订阅文件，请检查系统用户、钥匙串及目录权限")
	errVaultBusy  = errors.New("另一个网关正在使用订阅文件，请关闭它后刷新")
	errMissing    = errors.New("关联账号不存在，请刷新后重试")
	errLogin      = errors.New("订阅授权已失效，请在订阅账号页重新授权")
	errPermission = errors.New("未授权使用 ChatGPT 订阅，请重新授权并允许使用订阅计划")
	errNetwork    = errors.New("无法连接 OpenAI 官方服务，请检查网络后重试")
)

// Only View may be serialized to the admin UI. ID is locally generated.
// No provider can use a slash in its ID or register as chatgpt.
type View struct {
	ID, Name, Hint string
	Models         []config.Model
	Issue          string
	Codex          bool `json:",omitempty"`
	Draft          bool `json:",omitempty"`
	SessionOnly    bool `json:",omitempty"`
}
type account struct {
	View
	Subject, Client, Access, Refresh, Proof string
	Expiry                                  time.Time
	NeedsConsent                            bool
	VerifiedEmail                           string         `json:",omitempty"`
	QuotaIdentity                           *QuotaIdentity `json:",omitempty"`
}

// Keep the registration and history identity for a later sign-in. A grant
// that can no longer be renewed must also disappear from both model lookups.
func (a *account) clearGrant(reason error) {
	a.Access, a.Refresh, a.Expiry = "", "", time.Time{}
	a.Models, a.Issue = nil, reason.Error()
	a.NeedsConsent = errors.Is(reason, errPermission)
}

func (a account) expiredSession(now time.Time) bool {
	return a.Refresh == "" && a.Access != "" && !now.Before(a.Expiry)
}

type vault struct {
	Host     string
	Accounts []account
	unsaved  map[string]bool // In memory only, cleared by any successful vault write.
}
type Manager struct {
	path, callback string
	http           *http.Client
	keys           oidc.KeySet
	// Publish immutable snapshots. Serialize changes and rotating refresh
	// tokens, but never hold a lock for the lifetime of an inference stream.
	draft   atomic.Pointer[account]
	data    atomic.Pointer[vault]
	edit    sync.Mutex
	guard   *os.File
	busy    atomic.Bool // Retry an overlapping listener without locking normal reads.
	closed  bool
	issue   string
	login   sync.Mutex
	pending *attempt
}

func Open(configPath string, server config.Server) *Manager {
	tr := &http.Transport{
		Proxy:               func(r *http.Request) (*url.URL, error) { return config.SystemProxy(r.URL.Hostname(), server.Port), nil },
		DialContext:         (&net.Dialer{Timeout: 10 * time.Second, KeepAlive: 30 * time.Second}).DialContext,
		TLSHandshakeTimeout: 10 * time.Second, IdleConnTimeout: 90 * time.Second, ResponseHeaderTimeout: 10 * time.Minute,
		ForceAttemptHTTP2: true, DisableCompression: true,
	}
	return open(configPath, server, tr)
}
func open(path string, server config.Server, tr http.RoundTripper) *Manager {
	m := &Manager{path: path + ".subscriptions", callback: "http://" + server.Addr() + "/auth/callback",
		http: &http.Client{Transport: tr, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}}
	keysClient := *m.http
	keysClient.Timeout = 12 * time.Second
	m.keys = oidc.NewRemoteKeySet(oidc.ClientContext(context.Background(), &keysClient), issuer+"/.well-known/jwks.json")
	m.data.Store(&vault{})
	if _, err := os.Stat(m.path); !os.IsNotExist(err) {
		if err := m.claim(); err != nil && err != errVaultBusy {
			m.issue = err.Error()
		}
	}
	return m
}

// The previous listener may still be draining after releasing the port.
// Re-check on demand so a background gateway recovers even without the UI.
func (m *Manager) retryClaim() error {
	if !m.busy.Load() {
		return nil
	}
	m.edit.Lock()
	defer m.edit.Unlock()
	return m.claim()
}

// Only the Web listener may rotate a vault's refresh tokens. Also protect
// against a second process using a different port with the same config.
func (m *Manager) claim() error {
	if m.closed {
		return errStorage
	}
	if m.guard != nil {
		return nil
	}
	f, err := filelock.Acquire(m.path+".lock", 0)
	if errors.Is(err, filelock.ErrBusy) {
		m.busy.Store(true)
		return errVaultBusy
	}
	if err != nil {
		return errStorage
	}
	// A different listener may have created the vault since we started.
	// Read it under the lock before validating names or constructing a write.
	v, err := m.load()
	if err != nil {
		f.Close()
		return err
	}
	m.guard = f
	m.data.Store(v)
	m.busy.Store(false)
	return nil
}

func (m *Manager) Close() {
	m.edit.Lock()
	defer m.edit.Unlock()
	if v := m.data.Load(); len(v.unsaved) != 0 && !m.closed {
		_ = m.save(*v)
	}
	m.closed = true
	if m.guard != nil {
		m.guard.Close()
		m.guard = nil
	}
	m.http.CloseIdleConnections()
}

// Preview is read-only and does not compete with the Web listener.
func Preview(configPath string, base *config.Config) (*config.Config, error) {
	m := &Manager{path: configPath + ".subscriptions"}
	v, err := m.load()
	if err != nil {
		return nil, err
	}
	m.data.Store(v)
	views, _ := m.Views()
	return Catalog(base, views), nil
}

func (m *Manager) load() (*vault, error) {
	f, err := os.Open(m.path)
	if os.IsNotExist(err) {
		return &vault{}, nil
	}
	if err != nil {
		return nil, errStorage
	}
	defer f.Close()
	cipher, err := io.ReadAll(io.LimitReader(f, vaultLimit+1))
	if err != nil || len(cipher) > vaultLimit {
		return nil, errStorage
	}
	plain, err := secure.Open(vaultScope, string(cipher))
	var v vault
	if err != nil || json.Unmarshal([]byte(plain), &v) != nil || v.Host == "" {
		return nil, errStorage
	}
	// Older vaults stored only the display message and could retain a
	// revoked account's models. Normalize on read, including offline preview.
	for i := range v.Accounts {
		a := &v.Accounts[i]
		if a.QuotaIdentity != nil {
			a.Codex = true
			a.Issue = ""
			continue
		}
		if a.Access == "" && a.Refresh == "" || a.expiredSession(time.Now()) {
			if a.NeedsConsent || a.Issue == errPermission.Error() {
				a.clearGrant(errPermission)
			} else {
				a.clearGrant(errLogin)
			}
		}
	}
	return &v, nil
}
func (m *Manager) save(v vault) error {
	if m.issue != "" || m.closed || m.guard == nil {
		return errStorage
	}
	data, err := json.Marshal(v)
	if err != nil {
		return errStorage
	}
	cipher, err := secure.Seal(vaultScope, string(data))
	clear(data)
	if err != nil || len(cipher) > vaultLimit || config.WriteAtomic(m.path, []byte(cipher)) != nil {
		return errStorage
	}
	v.unsaved = nil
	m.data.Store(&v)
	return nil
}
func (v vault) withAccount(a account) vault {
	v.Accounts = slices.Clone(v.Accounts)
	i := v.index(a.ID)
	if i < 0 {
		v.Accounts = append(v.Accounts, a)
	} else {
		v.Accounts[i] = a
	}
	return v
}
func (m *Manager) replace(a account) error {
	return m.save(m.data.Load().withAccount(a))
}

// A rotation or withdrawal already took effect upstream. Keep it even if
// disk storage fails, and require a successful save before using this grant.
// Local edits (rename/remove) still take effect only after a successful write.
func (m *Manager) saveGrant(a account) error {
	v := m.data.Load().withAccount(a)
	if err := m.save(v); err != nil {
		v.unsaved = maps.Clone(v.unsaved)
		if v.unsaved == nil {
			v.unsaved = make(map[string]bool)
		}
		v.unsaved[a.ID] = true
		m.data.Store(&v)
		return err
	}
	return nil
}
func (v *vault) index(id string) int {
	return slices.IndexFunc(v.Accounts, func(a account) bool { return a.ID == id })
}
func (v *vault) get(id string) (account, error) {
	i := v.index(id)
	if i < 0 {
		return account{}, errMissing
	}
	return v.Accounts[i], nil
}
func (m *Manager) Views() ([]View, string) {
	if err := m.retryClaim(); err != nil {
		return []View{}, err.Error()
	}
	v := m.data.Load()
	views := make([]View, 0, len(v.Accounts))
	now := time.Now()
	for _, a := range v.Accounts {
		if a.QuotaIdentity == nil && a.expiredSession(now) {
			a.clearGrant(errLogin)
		}
		if a.QuotaIdentity != nil && len(a.Models) == 0 {
			a.Issue = errNoModels.Error()
		}
		if v.unsaved[a.ID] {
			a.Issue = "订阅变更尚未保存，请检查本机存储并刷新模型，暂勿退出网关"
		}
		a.Codex = a.QuotaIdentity != nil
		a.SessionOnly = !a.Codex && a.Access != "" && a.Refresh == ""
		views = append(views, a.View)
	}
	if a := m.draft.Load(); a != nil && v.index(a.ID) < 0 {
		views = append(views, a.View)
	}
	return views, m.issue
}

// Catalog is a projection for native integration only. The standalone
// gateway, provider editor and TOML never see these routes.
func Catalog(base *config.Config, views []View) *config.Config {
	if len(views) == 0 {
		return base
	}
	c := *base
	c.Routes = maps.Clone(base.Routes)
	for _, v := range views {
		for _, model := range v.Models {
			r := v.route(model)
			c.Routes[r.Slug] = r
		}
	}
	return &c
}
func (v View) route(model config.Model) config.Route {
	model.DisplayName += " · " + v.Name
	return config.Route{ProviderID: v.ID, Slug: v.ID + "/" + model.ID, Model: model}
}
func (m *Manager) Lookup(slug string) (config.Route, string, bool) {
	id, model, ok := strings.Cut(strings.TrimPrefix(slug, config.PlanPrefix), "/")
	if ok && strings.HasPrefix(slug, config.PlanPrefix) && m.retryClaim() == nil {
		a, err := m.data.Load().get(config.PlanPrefix + id)
		if err == nil && (a.QuotaIdentity != nil || !a.expiredSession(time.Now())) {
			for _, v := range a.Models {
				if v.ID == model {
					return a.route(v), a.Proof, true
				}
			}
		}
	}
	return config.Route{}, "", false
}
func (v *vault) validName(id, name string) error {
	if name == "" || utf8.RuneCountInString(name) > 32 || strings.IndexFunc(name, unicode.IsControl) >= 0 {
		return errors.New("请填写 1 到 32 个字符的账号名称")
	}
	for _, a := range v.Accounts {
		if a.ID != id && strings.EqualFold(a.Name, name) {
			return errors.New("请为不同订阅设置不同名称")
		}
	}
	return nil
}
func (m *Manager) Rename(id, name string) error {
	m.edit.Lock()
	defer m.edit.Unlock()
	v := m.data.Load()
	a, err := v.get(id)
	if err != nil {
		return err
	}
	name = strings.TrimSpace(name)
	if err = v.validName(id, name); err != nil {
		return err
	}
	a.Name = name
	return m.replace(a)
}

// Forget locally even when revocation is unavailable. The UI reports if
// the user also needs to disconnect the app in ChatGPT settings.
func (m *Manager) Remove(ctx context.Context, id string) (bool, error) {
	m.edit.Lock()
	v := *m.data.Load()
	a, err := v.get(id)
	if err == nil {
		i := v.index(id)
		v.Accounts = slices.Delete(slices.Clone(v.Accounts), i, i+1)
		err = m.save(v)
	}
	m.edit.Unlock()
	if err != nil {
		return false, err
	}
	if a.Refresh == "" {
		return true, nil
	}
	form := url.Values{"token": {a.Refresh}, "token_type_hint": {"refresh_token"}, "client_id": {a.Client}}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	for i := 0; i < 2; i++ {
		status, _, _ := m.request(ctx, issuer+"/api/accounts/oauth/revoke", form, "")
		if status == 200 {
			return true, nil
		}
		if status > 0 && status < 500 || ctx.Err() != nil {
			break
		}
		if i == 0 {
			time.Sleep(300 * time.Millisecond)
		}
	}
	return false, nil
}

func hostID() string {
	var b [16]byte
	rand.Read(b[:])
	b[6] = b[6]&0x0f | 0x40
	b[8] = b[8]&0x3f | 0x80
	return fmt.Sprintf("urn:uuid:%x-%x-%x-%x-%x", b[:4], b[4:6], b[6:8], b[8:10], b[10:])
}
