//go:build windows || (darwin && cgo && codexgo_testkeychain)

package subscription

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/rsa"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"codex-go/internal/catalog"
	"codex-go/internal/config"
	jose "github.com/go-jose/go-jose/v4"
	"golang.org/x/oauth2"
)

// All upstreams are in-process. The real OIDC verifier gets its public key
// through the same fixed-host route used in production.
type fakeOpenAI struct {
	t                                     *testing.T
	key                                   *rsa.PrivateKey
	auth                                  url.Values
	loginSubject, mode                    string
	modelBody                             string
	refreshStatus                         int
	refreshBody                           string
	refreshes, models, inference, revoked atomic.Int32
}

func (f *fakeOpenAI) RoundTrip(r *http.Request) (*http.Response, error) {
	w := httptest.NewRecorder()
	w.Header().Set("Content-Type", "application/json")
	if r.Header.Get("Cookie") != "" || r.Header.Get("ChatGPT-Account-ID") != "" {
		f.t.Error("native headers")
	}
	if r.URL.Host == "auth.openai.com" && r.Header.Get("Authorization") != "" {
		f.t.Error("bearer sent to OAuth server")
	}
	switch r.URL.String() {
	case issuer + "/.well-known/jwks.json":
		json.NewEncoder(w).Encode(jose.JSONWebKeySet{Keys: []jose.JSONWebKey{{Key: &f.key.PublicKey, Algorithm: "RS256", Use: "sig", KeyID: "test"}}})
	case issuer + "/api/accounts/oauth/token":
		if r.Context().Err() != nil {
			return nil, r.Context().Err()
		}
		if err := r.ParseForm(); err != nil || r.Method != "POST" || r.Form.Get("resource") != resource {
			f.t.Error("token form")
		}
		client := r.Form.Get("client_id")
		if client == "" || client == dynamicClient {
			f.t.Error("issued client id required")
		}
		if r.Form.Get("grant_type") == "refresh_token" {
			f.refreshes.Add(1)
			if r.Form.Get("refresh_token") != "refresh-"+client || r.Form.Has("scope") {
				f.t.Error("refresh token mismatch")
			}
			if f.refreshStatus != 0 {
				w.WriteHeader(f.refreshStatus)
				fmt.Fprint(w, f.refreshBody)
				break
			}
			json.NewEncoder(w).Encode(tokens{Access: "new-" + client, Refresh: "rotated-" + client, Type: "Bearer", Lifetime: "3600"})
			break
		}
		if r.Form.Get("code") != "simulated" || r.Form.Get("redirect_uri") != f.auth.Get("redirect_uri") || oauth2.S256ChallengeFromVerifier(r.Form.Get("code_verifier")) != f.auth.Get("code_challenge") {
			f.t.Error("bad PKCE exchange")
		}
		claims := map[string]any{"iss": issuer, "sub": f.loginSubject, "aud": client, "exp": time.Now().Unix() + 3600, "nonce": f.auth.Get("nonce"), "email": "synthetic@example.test"}
		switch f.mode {
		case "invalid_grant":
			w.WriteHeader(400)
			fmt.Fprint(w, `{"error":{"code":"invalid_grant","message":"private-upstream"}}`)
			return w.Result(), nil
		case "forbidden":
			w.WriteHeader(403)
			fmt.Fprint(w, `{"error":"private-upstream"}`)
			return w.Result(), nil
		case "nonce", "iss", "aud":
			claims[f.mode] = "other"
		case "exp":
			claims["exp"] = time.Now().Unix() - 3600
		case "redirect":
			w.Header().Set("Location", "https://untrusted.invalid/")
			w.WriteHeader(307)
			return w.Result(), nil
		}
		raw, _ := json.Marshal(claims)
		signer, err := jose.NewSigner(jose.SigningKey{Algorithm: jose.RS256, Key: f.key}, (&jose.SignerOptions{}).WithHeader("kid", "test"))
		if err != nil {
			return nil, err
		}
		signed, err := signer.Sign(raw)
		if err != nil {
			return nil, err
		}
		id, _ := signed.CompactSerialize()
		if f.mode == "tampered" {
			id += "xx"
		}
		scope := "openid " + planScope
		if f.mode == "ungranted" {
			scope = "openid"
		}
		t := tokens{Access: "access-" + client, Refresh: "refresh-" + client, Type: "Bearer", Scope: scope, ID: id, Lifetime: "3600"}
		switch f.mode {
		case "long":
			t.Lifetime = "864000"
		case "one-off":
			t.Refresh = ""
		case "identity-only":
			json.NewEncoder(w).Encode(map[string]string{"id_token": id, "scope": "openid"})
			return w.Result(), nil
		case "invalid-expiry":
			t.Lifetime = "0"
		case "quoted-expiry":
			raw, _ := json.Marshal(t)
			w.Write(bytes.Replace(raw, []byte(`"expires_in":3600`), []byte(`"expires_in":"3600"`), 1))
			return w.Result(), nil
		}
		json.NewEncoder(w).Encode(t)
	case resource + "/models":
		f.models.Add(1)
		if !strings.HasPrefix(r.Header.Get("Authorization"), "Bearer access-") || r.Method != "GET" {
			f.t.Error("wrong identity for catalog")
		}
		if f.modelBody != "" {
			fmt.Fprint(w, f.modelBody)
			break
		}
		fmt.Fprint(w, `{"models":[{"slug":"m","display_name":"Model","visibility":"list","supported_reasoning_levels":[{"effort":"high"}],"input_modalities":["text","image"]},{"slug":"hidden","visibility":"hide"},{"slug":"m","visibility":"list"}]}`)
	case resource + "/responses":
		f.inference.Add(1)
		if r.Header.Get("Authorization") != "Bearer new-clientB" || r.Method != "POST" || r.Header.Get("Accept") != "text/event-stream" {
			f.t.Error("wrong grant for inference")
		}
		w.WriteHeader(429)
	case issuer + "/api/accounts/oauth/revoke":
		f.revoked.Add(1)
		if r.FormValue("token") != "rotated-clientB" || r.FormValue("client_id") != "clientB" {
			f.t.Error("revoked wrong session")
		}
		w.WriteHeader(200)
	default:
		f.t.Errorf("unexpected upstream host %s", r.URL.Host)
	}
	return w.Result(), nil
}

func TestSingleCodexLoginDraft(t *testing.T) {
	m, _ := fixture(t)
	id, err := m.Draft("Test")
	if err != nil {
		t.Fatal(err)
	}
	views, _ := m.Views()
	if len(views) != 1 || !views[0].Draft || len(views[0].Models) != 0 {
		t.Fatal("unconfirmed login visible as a subscription")
	}
	if _, err = os.Stat(m.path); !os.IsNotExist(err) {
		t.Fatal("persisted pending login")
	}
	identity := &QuotaIdentity{Email: "a@example.test", Workspace: "Team", AccountID: "test-workspace", Plan: "promax"}
	models := []config.Model{{ID: "target", DisplayName: "Test", Enabled: true, Fast: true,
		Window: 272000, MaxWindow: 872000, EffectiveWindowPercent: 95, ExperimentalContext: true}}
	if err = m.SaveCodex(id, identity, models); err != nil {
		t.Fatal(err)
	}
	if err = m.Rename(id, "Renamed"); err != nil {
		t.Fatal(err)
	}
	v, err := m.load()
	if err != nil || len(v.Accounts) != 1 {
		t.Fatal("missing persisted account", err)
	}
	m.data.Store(v)
	a := v.Accounts[0]
	if !a.Codex || a.Draft || a.Name != "Renamed" || a.Access != "" || a.Refresh != "" || a.Client != "" || a.QuotaIdentity == nil || *a.QuotaIdentity != *identity {
		t.Fatal("invalid Codex binding")
	}
	slug := id + "/target"
	if r, proof, ok := m.LookupCodex(slug); !ok || r.ProviderID != id || proof == "" {
		t.Fatal("lost published identity")
	} else if r.Model.Window != 272000 || r.Model.MaxWindow != 872000 || r.Model.EffectiveWindowPercent != 95 || !r.Model.ExperimentalContext {
		t.Fatal("lost linked context metadata after reload")
	} else if !r.Model.Fast {
		t.Fatal("lost Fast support after reload")
	}
	other, err := m.Draft("Other")
	if err != nil || m.SaveCodex(other, identity, models) == nil {
		t.Fatal("duplicate identity accepted")
	}
	m.CancelDraft(other)
	if views, _ = m.Views(); len(views) != 1 {
		t.Fatal("pending item not cancelled")
	}
	if err = m.BindQuota(id, nil); err != nil {
		t.Fatal(err)
	}
	if _, _, ok := m.LookupCodex(slug); ok {
		t.Fatal("detached profile still usable")
	}
}

func TestCodexWithdrawals(t *testing.T) {
	m, f := fixture(t)
	id, err := m.Draft("Test")
	if err != nil {
		t.Fatal(err)
	}
	original := &QuotaIdentity{Email: "a@example.test", Workspace: "Team", AccountID: "account1"}
	if err = m.SaveCodex(id, original, []config.Model{{ID: "target", Enabled: true}}); err != nil {
		t.Fatal(err)
	}
	slug := id + "/target"
	blocked := *original
	blocked.Mismatch = true
	if err = m.BindQuota(id, &blocked); err != nil {
		t.Fatal(err)
	}
	m.Close()
	next := open(strings.TrimSuffix(m.path, ".subscriptions"), config.Server{Host: "127.0.0.1", Port: 12346}, f)
	defer next.Close()
	if _, _, ok := next.LookupCodex(slug); ok {
		t.Fatal("restarted with a mismatched login enabled")
	}
	if err = next.BindQuota(id, original); err != nil {
		t.Fatal(err)
	}
	if _, _, ok := next.LookupCodex(slug); !ok {
		t.Fatal("matching identity did not restore the existing model")
	}

	// A failed write must not keep an ineligible model routable. Retry on close.
	next.path = filepath.Join(t.TempDir(), "missing", "vault")
	err = next.SaveCodex(id, original, []config.Model{})
	next.path = m.path
	if !errors.Is(err, errStorage) {
		t.Fatalf("expected storage error: %v", err)
	}
	if _, _, ok := next.LookupCodex(slug); ok {
		t.Fatal("stale model still routable after write failure")
	}
	next.Close()
	saved, err := next.load()
	if err != nil || len(saved.Accounts) != 1 {
		t.Fatalf("missing account on retry: %v", err)
	}
	a := saved.Accounts[0]
	if len(a.Models) != 0 || a.QuotaIdentity == nil || *a.QuotaIdentity != *original {
		t.Fatal("model withdrawal lost or binding changed")
	}
}

func TestIndependentQuotaBinding(t *testing.T) {
	m, f := fixture(t)
	_, q := f.start(m, "", "Office", "clientB")
	if err := m.Complete(context.Background(), q); err != nil {
		t.Fatal(err)
	}
	views, _ := m.Views()
	id := views[0].ID
	if m.CheckQuotaEmail(id, "someone@example.test") == nil {
		t.Fatal("allowed a similar masked email")
	}
	a := &QuotaIdentity{Email: "synthetic@example.test", Workspace: "test-team", AccountID: "test-workspace"}
	if err := m.BindQuota(id, a); err != nil {
		t.Fatal(err)
	}
	v, err := m.load()
	if err != nil || v.Accounts[0].QuotaIdentity == nil || *v.Accounts[0].QuotaIdentity != *a {
		t.Fatal("lost binding")
	}
	b, _ := json.Marshal(views)
	if bytes.Contains(b, []byte(a.Email)) || bytes.Contains(b, []byte(a.AccountID)) {
		t.Fatal("private identity in view")
	}
	if err := m.BindQuota(id, nil); err != nil {
		t.Fatal(err)
	}
	if identity, err := m.QuotaIdentity(id); identity != nil || err != nil {
		t.Fatal("not detached")
	}
}

func fixture(t *testing.T) (*Manager, *fakeOpenAI) {
	t.Helper()
	dir := t.TempDir()
	t.Setenv("CODEX_GO_HOME", dir)
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	f := &fakeOpenAI{t: t, key: key, loginSubject: "person"}
	m := open(filepath.Join(dir, "config.toml"), config.Server{Host: "127.0.0.1", Port: 12345}, f)
	t.Cleanup(m.Close)
	return m, f
}
func (f *fakeOpenAI) start(m *Manager, id, name, client string) (Login, url.Values) {
	f.t.Helper()
	result, err := m.Begin(id, name)
	if err != nil {
		f.t.Fatal(err)
	}
	u, err := url.Parse(result.URL)
	if err != nil || u.Host != "auth.openai.com" || u.Path != "/api/accounts/authorize" {
		f.t.Fatal("authorization destination")
	}
	q := u.Query()
	if q.Get("redirect_uri") != "http://127.0.0.1:12345/auth/callback" || q.Get("nonce") == "" || q.Get("state") == "" || q.Get("code_challenge_method") != "S256" || q.Get("ext_agent_host_id") == "" || !strings.Contains(q.Get("scope"), planScope) {
		f.t.Fatal("invalid authorization request")
	}
	if f.auth != nil && (f.auth.Get("ext_agent_host_id") != q.Get("ext_agent_host_id") || f.auth.Get("nonce") == q.Get("nonce")) {
		f.t.Fatal("unstable host or reused nonce")
	}
	f.auth = q
	reply := url.Values{"code": {"simulated"}, "state": {q.Get("state")}}
	if id == "" {
		if q.Get("client_id") != dynamicClient || q.Get("agent_name_hint") != "codex-go" || q.Has("prompt") {
			f.t.Fatal("registration")
		}
		reply.Set("client_id", client)
	} else if q.Get("client_id") != client || q.Has("agent_name_hint") {
		f.t.Fatal("reauthorization")
	}
	return result, reply
}

func TestPlans(t *testing.T) {
	m, f := fixture(t)
	ctx := context.Background()
	for _, name := range []string{"B", "C"} {
		login, q := f.start(m, "", name, "client"+name)
		if err := m.Complete(ctx, q); err != nil {
			t.Fatal(err)
		}
		if progress := m.Progress(); progress == nil || progress.ID != login.ID || progress.Stage != "saved" {
			t.Fatal("login not saved")
		}
		if m.Complete(ctx, q) == nil {
			t.Fatal("accepted callback replay")
		}
	}
	views, issue := m.Views()
	if issue != "" || len(views) != 2 || views[0].ID == views[1].ID || len(views[0].Models) != 1 || !views[0].Models[0].Image {
		t.Fatal("account separation", issue)
	}
	id := views[0].ID
	c := &config.Config{Routes: map[string]config.Route{}}
	catalog := Catalog(c, views)
	if len(catalog.Routes) != 2 || len(c.Routes) != 0 || catalog.Routes[id+"/m"].Model.DisplayName != "Model · B" {
		t.Fatal("bad projection")
	}
	disk, err := os.ReadFile(m.path)
	if err != nil {
		t.Fatal(err)
	}
	ui, _ := json.Marshal(views)
	for _, secret := range []string{"access-client", "refresh-client", "clientB", "synthetic@", "person", m.data.Load().Accounts[0].Proof} {
		if bytes.Contains(disk, []byte(secret)) || bytes.Contains(ui, []byte(secret)) {
			t.Fatal("exposed account data")
		}
	}
	if m.Rename(id, "C") == nil || m.Rename(id, "Personal") != nil {
		t.Fatal("rename")
	}
	if err := m.RefreshModels(ctx, id); err != nil {
		t.Fatal(err)
	}
	_, q := f.start(m, id, "", "clientB")
	if f.auth.Has("prompt") {
		t.Fatal("unexpected consent prompt on routine reauthorization")
	}
	if err := m.Complete(ctx, q); err != nil {
		t.Fatal(err)
	}
	a, _ := m.data.Load().get(id)
	a.Expiry = time.Now().Add(-time.Minute)
	if err := m.replace(a); err != nil {
		t.Fatal(err)
	}
	route, key, ok := m.Lookup(id + "/m")
	if !ok || key != a.Proof {
		t.Fatal("missing alias")
	}
	var wg sync.WaitGroup
	for range 10 {
		wg.Go(func() {
			send, err := m.PrepareResponse(ctx, route, strings.NewReader("{}"), 2)
			if err != nil {
				t.Error("prepare inference", err)
				return
			}
			res, err := send()
			if err != nil || res.StatusCode != 429 {
				t.Error("inference", err)
				return
			}
			res.Body.Close()
		})
	}
	wg.Wait()
	if f.inference.Load() != 10 || f.refreshes.Load() != 1 {
		t.Fatal("concurrent token refresh or replay")
	}
	path := strings.TrimSuffix(m.path, ".subscriptions")
	other := open(path, config.Server{Host: "127.0.0.1", Port: 23456}, f)
	if views, issue := other.Views(); len(views) > 0 || issue == "" {
		t.Fatal("parallel writer")
	}
	other.Close()
	if preview, err := Preview(path, c); err != nil || len(preview.Routes) != 2 {
		t.Fatal("read-only preview", err)
	}
	m.Close()
	m2 := open(path, config.Server{Host: "127.0.0.1", Port: 12345}, f)
	defer m2.Close()
	b, err := m2.data.Load().get(id)
	if err != nil || b.Name != "Personal" || b.Refresh != "rotated-clientB" || b.Proof != key {
		t.Fatal("session persistence")
	}
	if ok, err := m2.Remove(ctx, id); err != nil || !ok || f.revoked.Load() != 1 {
		t.Fatal("revoke", err)
	}
	if _, _, ok := m2.Lookup(route.Slug); ok {
		t.Fatal("removed session remains routable")
	}
	if rest, _ := m2.Views(); len(rest) != 1 || rest[0].Name != "C" {
		t.Fatal("unrelated account removed")
	}
}

func TestLoginResult(t *testing.T) {
	m, f := fixture(t)
	for _, mode := range []string{"long", "quoted-expiry", "one-off", "identity-only"} {
		f.mode = mode
		login, q := f.start(m, "", mode, "client-"+mode)
		ctx, cancel := context.WithCancel(context.Background())
		cancel() // The browser tab closed after delivering the callback.
		before := f.models.Load()
		if err := m.Complete(ctx, q); err != nil {
			t.Fatal(mode, err)
		}
		if p := m.Progress(); p.ID != login.ID || p.Stage != "saved" || p.Error != "" {
			t.Fatal("unexpected progress", mode)
		}
		views, _ := m.Views()
		v := views[len(views)-1]
		a, err := m.data.Load().get(v.ID)
		if err != nil || a.Name != mode {
			t.Fatal("account missing", mode)
		}
		if mode == "identity-only" {
			if !a.NeedsConsent || a.Access != "" || len(v.Models) != 0 || f.models.Load() != before {
				t.Fatal("ungranted identity used a plan")
			}
			continue
		}
		if len(v.Models) != 1 || time.Until(a.Expiry) <= time.Minute || time.Until(a.Expiry) > 24*time.Hour || v.SessionOnly != (mode == "one-off") {
			t.Fatal("unsupported grant handling", mode)
		}
		if v.SessionOnly {
			if _, err := m.access(context.Background(), a.ID); err != nil {
				t.Fatal("valid access token unavailable")
			}
			a.Expiry = time.Time{}
			if err := m.replace(a); err != nil {
				t.Fatal(err)
			}
			if _, err := m.access(context.Background(), a.ID); !errors.Is(err, errLogin) {
				t.Fatal("expired one-off grant")
			}
			if _, _, ok := m.Lookup(a.ID + "/m"); ok || f.refreshes.Load() != 0 {
				t.Fatal("expired one-off grant still available")
			}
		}
	}
}

func TestLoginFailureAndRetry(t *testing.T) {
	m, f := fixture(t)
	ctx := context.Background()
	for _, tc := range []struct{ mode, want string }{{"forbidden", "HTTP 403"}, {"invalid-expiry", "expires_in"}, {"invalid_grant", "授权码"}} {
		f.mode = tc.mode
		login, q := f.start(m, "", "Office", "clientB")
		if err := m.Complete(ctx, q); err == nil {
			t.Fatal(tc.mode)
		}
		p := m.Progress()
		data, _ := json.Marshal(p)
		if p.ID != login.ID || p.Stage != "failed" || !strings.Contains(p.Error, tc.want) || len(m.data.Load().Accounts) != 0 {
			t.Fatal("missing actionable failure", tc.mode)
		}
		for _, secret := range []string{"private-upstream", q.Get("state"), "clientB", "simulated", f.auth.Get("nonce"), "access-"} {
			if strings.Contains(string(data), secret) {
				t.Fatal("sensitive error detail")
			}
		}
	}
	old := f.auth
	next, err := m.Retry(m.Progress().ID)
	if err != nil {
		t.Fatal(err)
	}
	u, _ := url.Parse(next.URL)
	f.auth = u.Query()
	if f.auth.Get("client_id") != "clientB" || f.auth.Has("agent_name_hint") || f.auth.Get("state") == old.Get("state") || f.auth.Get("nonce") == old.Get("nonce") || f.auth.Get("code_challenge") == old.Get("code_challenge") {
		t.Fatal("retry did not preserve registration and rotate request")
	}
	f.mode = ""
	if err := m.Complete(ctx, url.Values{"code": {"simulated"}, "state": {f.auth.Get("state")}}); err != nil {
		t.Fatal(err)
	}
	if views, _ := m.Views(); len(views) != 1 || views[0].Name != "Office" || len(views[0].Models) != 1 {
		t.Fatal("account not added after recovery")
	}
	if _, err = m.Retry(next.ID); err == nil {
		t.Fatal("replayed successful login")
	}
}

func TestRejectLogin(t *testing.T) {
	m, f := fixture(t)
	ctx := context.Background()
	login, q := f.start(m, "", "B", "clientB")
	q.Set("state", "bad")
	if m.Complete(ctx, q) == nil {
		t.Fatal("state mismatch")
	}
	if err := m.Cancel(login.ID); err != nil {
		t.Fatal(err)
	}
	q.Set("state", f.auth.Get("state"))
	if m.Complete(ctx, q) == nil {
		t.Fatal("cancelled")
	}
	for _, mode := range []string{"nonce", "iss", "aud", "exp", "tampered", "redirect", "missing", "denied", "expired"} {
		f.mode = mode
		_, q = f.start(m, "", "B", "clientB")
		switch mode {
		case "missing":
			q.Del("client_id")
		case "denied":
			q.Set("error", "access_denied")
		case "expired":
			m.pending.until = time.Now().Add(-time.Minute)
		}
		if err := m.Complete(ctx, q); err == nil {
			t.Fatal(mode)
		}
	}
	f.mode = "ungranted"
	_, q = f.start(m, "", "B", "clientB")
	if err := m.Complete(ctx, q); err != nil {
		t.Fatal(err)
	}
	views, _ := m.Views()
	if len(views) != 1 || views[0].Issue == "" || len(views[0].Models) > 0 || f.models.Load() != 0 {
		t.Fatal("scope not enforced")
	}
	id := views[0].ID
	f.mode = ""
	_, q = f.start(m, id, "", "clientB")
	q.Set("client_id", "clientC")
	if !errors.Is(m.Complete(ctx, q), errIdentity) {
		t.Fatal("changed client")
	}
	f.loginSubject = "another"
	_, q = f.start(m, id, "", "clientB")
	if !errors.Is(m.Complete(ctx, q), errIdentity) {
		t.Fatal("changed account")
	}
	if _, _, ok := m.Lookup(id + "/m"); ok {
		t.Fatal("unverified registration active")
	}
	f.loginSubject = "person"
	_, q = f.start(m, id, "", "clientB")
	if f.auth.Get("prompt") != "consent" {
		t.Fatal("missing explicit consent after plan permission was declined")
	}
	if err := m.Complete(ctx, q); err != nil {
		t.Fatal(err)
	}
	if _, _, ok := m.Lookup(id + "/m"); !ok {
		t.Fatal("plan permission not restored")
	}
	f.start(m, id, "", "clientB")
	if f.auth.Has("prompt") {
		t.Fatal("consent prompt persisted after authorization")
	}
}

func TestRefreshFailures(t *testing.T) {
	m, f := fixture(t)
	ctx := context.Background()
	_, q := f.start(m, "", "B", "clientB")
	if err := m.Complete(ctx, q); err != nil {
		t.Fatal(err)
	}
	a := m.data.Load().Accounts[0]
	a.Expiry = time.Time{}
	if err := m.replace(a); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		status int
		body   string
	}{
		{503, `{"error":"temporarily_unavailable"}`},
		{400, `{"error":"invalid_client"}`},
		{400, `{"error":"unknown"}`},
	} {
		f.refreshStatus, f.refreshBody = tc.status, tc.body
		if _, err := m.access(ctx, a.ID); err == nil || errors.Is(err, errLogin) {
			t.Fatal("unexpected refresh classification", err)
		}
		if curr := m.data.Load().Accounts[0]; curr.Refresh != a.Refresh || curr.Issue != "" || len(curr.Models) != 1 {
			t.Fatal("non-terminal failure lost the saved grant")
		}
	}
	for _, code := range []string{"invalid_grant", "invalid_refresh_token", "token_expired", "refresh_token_expired", "refresh_token_invalidated", "refresh_token_reused"} {
		if err := m.replace(a); err != nil {
			t.Fatal(err)
		}
		f.refreshStatus = 400
		f.refreshBody = fmt.Sprintf(`{"error":"%s"}`, code)
		if code == "refresh_token_reused" {
			f.refreshBody = `{"error":{"code":"refresh_token_reused"}}`
		}
		before := f.refreshes.Load()
		for range 2 {
			if _, err := m.access(ctx, a.ID); !errors.Is(err, errLogin) {
				t.Fatal(code, err)
			}
		}
		curr := m.data.Load().Accounts[0]
		if f.refreshes.Load() != before+1 || curr.Issue == "" || curr.Access != "" || curr.Refresh != "" || len(curr.Models) != 0 {
			t.Fatal("revoked session was retained or retried", code)
		}
		if _, _, ok := m.Lookup(a.ID + "/m"); ok {
			t.Fatal("revoked model still routable", code)
		}
	}
	base := &config.Config{Routes: map[string]config.Route{}}
	preview, err := Preview(strings.TrimSuffix(m.path, ".subscriptions"), base)
	if err != nil || len(preview.Routes) != 0 {
		t.Fatal("revoked model publishable", err)
	}
	_, q = f.start(m, a.ID, "", "clientB")
	if f.auth.Has("prompt") {
		t.Fatal("credential expiry alone should not force consent")
	}
	if err := m.Complete(ctx, q); err != nil {
		t.Fatal(err)
	}
	if _, key, ok := m.Lookup(a.ID + "/m"); !ok || key != a.Proof {
		t.Fatal("registered account did not recover")
	}
}

func TestRotationSurvivesWriteFailure(t *testing.T) {
	for _, retry := range []string{"access", "rename", "close"} {
		t.Run(retry, func(t *testing.T) {
			m, f := fixture(t)
			_, q := f.start(m, "", "B", "clientB")
			if err := m.Complete(t.Context(), q); err != nil {
				t.Fatal(err)
			}
			a := m.data.Load().Accounts[0]
			a.Expiry = time.Time{}
			if err := m.replace(a); err != nil {
				t.Fatal(err)
			}
			original := m.path
			m.path = filepath.Join(t.TempDir(), "missing", "vault")
			for range 2 {
				if _, err := m.access(t.Context(), a.ID); !errors.Is(err, errStorage) {
					t.Fatal("unsaved grant used", err)
				}
			}
			if views, _ := m.Views(); views[0].Issue == "" || f.refreshes.Load() != 1 {
				t.Fatal("missing storage warning or repeated rotation")
			}
			m.path = original
			switch retry {
			case "access":
				curr, err := m.access(t.Context(), a.ID)
				if err != nil || curr.Access != "new-clientB" {
					t.Fatal("failed to reuse pending grant", err)
				}
			case "rename":
				if err := m.Rename(a.ID, "Updated"); err != nil {
					t.Fatal(err)
				}
			}
			if retry != "close" {
				if views, _ := m.Views(); views[0].Issue != "" {
					t.Fatal("storage warning persisted")
				}
			}
			m.Close()
			v, err := m.load()
			if err != nil || v.Accounts[0].Refresh != "rotated-clientB" || f.refreshes.Load() != 1 {
				t.Fatal("lost replacement refresh token", err)
			}
		})
	}
}

func TestLinkedReasoningSummary(t *testing.T) {
	m, f := fixture(t)
	_, q := f.start(m, "", "B", "clientB")
	if err := m.Complete(t.Context(), q); err != nil {
		t.Fatal(err)
	}
	id := m.data.Load().Accounts[0].ID
	base := &config.Config{Routes: map[string]config.Route{
		"p/m": {ProviderID: "p", Slug: "p/m", Model: config.Model{ID: "m", Summary: true}},
	}}
	for _, tc := range []struct {
		body      string
		supported bool
		want      string
	}{
		{`{"slug":"m","visibility":"list","supports_reasoning_summary_parameter":true,"default_reasoning_summary":"none"}`, true, "auto"},
		{`{"slug":"m","visibility":"list","supports_reasoning_summary_parameter":false}`, false, "none"},
		{`{"slug":"m","visibility":"list"}`, false, "none"},
	} {
		f.modelBody = `{"models":[` + tc.body + `]}`
		if err := m.RefreshModels(t.Context(), id); err != nil {
			t.Fatal(err)
		}
		views, _ := m.Views()
		data, err := catalog.Render(Catalog(base, views))
		if err != nil {
			t.Fatal(err)
		}
		var doc struct {
			Models []struct {
				Slug      string
				Supported bool   `json:"supports_reasoning_summary_parameter"`
				Default   string `json:"default_reasoning_summary"`
			}
		}
		if err := json.Unmarshal(data, &doc); err != nil {
			t.Fatal(err)
		}
		defaults := map[string]string{}
		for _, row := range doc.Models {
			defaults[row.Slug] = row.Default
			if row.Slug == id+"/m" && row.Supported != tc.supported {
				t.Errorf("%s: support = %v", tc.body, row.Supported)
			}
		}
		if defaults[id+"/m"] != tc.want || defaults["p/m"] != "none" {
			t.Errorf("%s: defaults = %v", tc.body, defaults)
		}
	}
}

func TestRefreshEmptyCatalog(t *testing.T) {
	m, f := fixture(t)
	_, q := f.start(m, "", "B", "clientB")
	if err := m.Complete(t.Context(), q); err != nil {
		t.Fatal(err)
	}
	a := m.data.Load().Accounts[0]
	route := a.route(a.Models[0])
	for _, body := range []string{`{}`, `{"models":null}`, `{"models":[{}]}`, `{"models":`} {
		f.modelBody = body
		if err := m.RefreshModels(t.Context(), a.ID); err == nil || errors.Is(err, errNoModels) {
			t.Fatal("accepted malformed catalog")
		}
		if _, _, ok := m.Lookup(route.Slug); !ok {
			t.Fatal("lost models after malformed response")
		}
	}
	for _, body := range []string{`{"models":[]}`, `{"models":[{"slug":"m","visibility":"hide"}]}`} {
		f.modelBody = body
		if err := m.RefreshModels(t.Context(), a.ID); !errors.Is(err, errNoModels) {
			t.Fatal("empty catalog", err)
		}
		views, _ := m.Views()
		if len(views[0].Models) != 0 || views[0].Issue == "" {
			t.Fatal("empty catalog not reflected in UI")
		}
		if _, _, ok := m.Lookup(route.Slug); ok {
			t.Fatal("stale model still routable")
		}
		if send, err := m.PrepareResponse(t.Context(), route, nil, 0); err == nil || send != nil {
			t.Fatal("stale route accepted")
		}
		if saved, err := m.load(); err != nil || len(saved.Accounts[0].Models) != 0 || saved.Accounts[0].Refresh != a.Refresh {
			t.Fatal("catalog withdrawal did not preserve credentials", err)
		}
		f.modelBody = ""
		if err := m.RefreshModels(t.Context(), a.ID); err != nil {
			t.Fatal(err)
		}
		if _, _, ok := m.Lookup(route.Slug); !ok {
			t.Fatal("model not restored")
		}
	}
}

func TestExpiredSessionBeforeFirstRequest(t *testing.T) {
	m, f := fixture(t)
	f.mode = "one-off"
	_, q := f.start(m, "", "B", "clientB")
	if err := m.Complete(t.Context(), q); err != nil {
		t.Fatal(err)
	}
	a := m.data.Load().Accounts[0]
	a.Expiry = time.Now().Add(-time.Second)
	if err := m.replace(a); err != nil {
		t.Fatal(err)
	}
	views, _ := m.Views()
	if len(views[0].Models) != 0 || views[0].Issue != errLogin.Error() || views[0].SessionOnly {
		t.Fatal("expired account presented as authorized")
	}
	if _, _, ok := m.Lookup(a.ID + "/m"); ok {
		t.Fatal("expired alias still routable")
	}
	base := &config.Config{Routes: map[string]config.Route{}}
	c, err := Preview(strings.TrimSuffix(m.path, ".subscriptions"), base)
	if err != nil || len(c.Routes) != 0 || f.refreshes.Load() != 0 {
		t.Fatal("offline preview published expired models", err)
	}
}

func TestLegacyGrantRecovery(t *testing.T) {
	m, f := fixture(t)
	if err := m.claim(); err != nil {
		t.Fatal(err)
	}
	// Old records have no NeedsConsent flag and may include stale models.
	v := vault{Host: hostID(), Accounts: []account{
		{View: View{ID: "chatgpt/a", Name: "A", Issue: errLogin.Error(), Models: []config.Model{{ID: "m"}}}, Client: "clientA"},
		{View: View{ID: "chatgpt/b", Name: "B", Issue: errPermission.Error()}, Client: "clientB"},
	}}
	if err := m.save(v); err != nil {
		t.Fatal(err)
	}
	m.Close()
	path := strings.TrimSuffix(m.path, ".subscriptions")
	next := open(path, config.Server{Host: "127.0.0.1", Port: 12345}, f)
	defer next.Close()
	if _, _, ok := next.Lookup("chatgpt/a/m"); ok {
		t.Fatal("stale model restored after restart")
	}
	base := &config.Config{Routes: map[string]config.Route{}}
	if c, err := Preview(path, base); err != nil || len(c.Routes) != 0 {
		t.Fatal("offline preview contains a revoked model", err)
	}
	f.start(next, "chatgpt/b", "", "clientB")
	if f.auth.Get("prompt") != "consent" || f.auth.Get("ext_agent_host_id") != v.Host {
		t.Fatal("lost consent state or host identity on restart")
	}
}

func TestUnreadableVault(t *testing.T) {
	m, f := fixture(t)
	m.Close()
	late := open(strings.TrimSuffix(m.path, ".subscriptions"), config.Server{Host: "127.0.0.1", Port: 12346}, f)
	defer late.Close()
	if err := os.WriteFile(m.path, []byte("corrupt"), 0600); err != nil {
		t.Fatal(err)
	}
	next := open(strings.TrimSuffix(m.path, ".subscriptions"), config.Server{Host: "127.0.0.1", Port: 12345}, f)
	defer next.Close()
	if _, err := late.Draft("Other"); !errors.Is(err, errStorage) {
		t.Fatalf("accepted a late unreadable vault: %v", err)
	}
	if _, err := next.Begin("", "Other"); err == nil {
		t.Fatal("unreadable file overwritten")
	}
	disk, _ := os.ReadFile(m.path)
	if string(disk) != "corrupt" {
		t.Fatal("changed corrupt vault")
	}
}

func TestExistingVaultHandoff(t *testing.T) {
	first, f := fixture(t)
	id, err := first.Draft("alpha")
	if err != nil {
		t.Fatal(err)
	}
	if err = first.SaveCodex(id, &QuotaIdentity{Email: "a@example.test", Workspace: "Team", AccountID: "alpha"}, []config.Model{{ID: "test", Enabled: true}}); err != nil {
		t.Fatal(err)
	}
	path := strings.TrimSuffix(first.path, ".subscriptions")
	server := config.Server{Host: "127.0.0.1", Port: 12346}
	second := open(path, server, f)
	defer second.Close()
	if views, issue := second.Views(); len(views) != 0 || issue == "" {
		t.Fatal("read a busy vault")
	}
	if _, err = second.Draft("beta"); err == nil {
		t.Fatal("two writers acquired the same vault")
	}
	if err = first.Rename(id, "updated"); err != nil {
		t.Fatal(err)
	}
	first.Close()
	if _, _, ok := second.LookupCodex(id + "/test"); !ok {
		t.Error("route not restored after the old listener released the lock")
	}
	if views, issue := second.Views(); issue != "" || len(views) != 1 || views[0].Name != "updated" {
		t.Fatal("did not load the final snapshot on handoff", issue)
	}
	third := open(path, server, f)
	defer third.Close()
	second.Close()
	if _, err = third.Draft("beta"); err != nil {
		t.Fatal("draft could not take over a released vault", err)
	}
	if views, issue := third.Views(); issue != "" || len(views) != 2 || views[0].ID != id {
		t.Fatal("draft lost an existing binding", issue)
	}
}

func TestDraftAfterVaultHandoff(t *testing.T) {
	first, f := fixture(t)
	second := open(strings.TrimSuffix(first.path, ".subscriptions"), config.Server{Host: "127.0.0.1", Port: 12346}, f)
	defer second.Close()
	add := func(m *Manager, name string) string {
		t.Helper()
		id, err := m.Draft(name)
		if err != nil {
			t.Fatal(err)
		}
		identity := &QuotaIdentity{Email: name + "@example.test", Workspace: "Team", AccountID: name}
		if err = m.SaveCodex(id, identity, []config.Model{{ID: "target", Enabled: true}}); err != nil {
			t.Fatal(err)
		}
		return id
	}
	a := add(first, "alpha")
	host := first.data.Load().Host
	if _, err := second.Draft("beta"); err == nil {
		t.Fatal("second writer acquired a busy vault")
	}
	first.Close()
	if id, err := second.Draft("alpha"); err == nil {
		t.Error("duplicate name accepted after handoff")
		second.CancelDraft(id)
	}
	b := add(second, "beta")
	v, err := second.load()
	if err != nil || v.Host != host || len(v.Accounts) != 2 || v.index(a) < 0 || v.index(b) < 0 {
		t.Fatalf("vault not preserved across handoff: %v", err)
	}
}
