//go:build windows || (darwin && cgo && codexgo_testkeychain)

package admin

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"codex-go/configs"
	"codex-go/internal/integration"
	"codex-go/internal/proxy"
	"codex-go/internal/quota"
	"codex-go/internal/secure"
)

func TestAccountOnlyIntegration(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("CODEX_GO_HOME", dir)
	home := integration.Home(t.TempDir())
	path := filepath.Join(dir, "config.toml")
	const alias = "chatgpt/localmock/target"
	// No usable network credentials. Exercise the native catalog independently
	// of both provider TOML and the OAuth protocol tests.
	cipher, err := secure.Seal("subscriptions/v1/https://api.openai.com/v1", `{"Host":"local","Accounts":[{"ID":"chatgpt/localmock","Name":"Work","Access":"private-access","Refresh":"private-refresh","Proof":"private-proof","Subject":"private-sub","Client":"private-client","Models":[{"ID":"target","DisplayName":"Target","Enabled":true}]}]}`)
	if err != nil {
		t.Fatal(err)
	}
	for file, b := range map[string][]byte{path: configs.Example, path + ".subscriptions": []byte(cipher),
		filepath.Join(string(home), "config.toml"):       []byte("model='native'\n"),
		filepath.Join(string(home), "models_cache.json"): []byte(`{"models":[{"slug":"native","visibility":"list"}]}`)} {
		if err := os.WriteFile(file, b, 0600); err != nil {
			t.Fatal(err)
		}
	}
	g, err := proxy.NewManaged(path, strings.Repeat("g", 48))
	if err != nil {
		t.Fatal(err)
	}
	defer g.Close()
	s := New(g, home, "root", "test", &fakeStartup{})
	defer s.Close()
	token := ""
	post := func(action string, cmd command, code int) string {
		t.Helper()
		b, _ := json.Marshal(cmd)
		req := httptest.NewRequest("POST", "/admin/api/account/"+action, strings.NewReader(string(b)))
		req.Host = g.Addr()
		req.Header.Set("Origin", "http://"+g.Addr())
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-Codex-Go", "admin")
		req.Header.Set("X-Session", token)
		w := httptest.NewRecorder()
		s.ServeHTTP(w, req)
		if w.Code != code || strings.Contains(w.Body.String(), "private-") {
			t.Fatalf("action %s failed status or secret check: %d", action, w.Code)
		}
		return w.Body.String()
	}
	reads := 0
	s.readPrimary = func(_ context.Context, dir string) (quota.Primary, error) {
		reads++
		if dir != string(home) {
			t.Fatal("primary query used another profile")
		}
		return quota.Primary{Plan: "prolite"}, nil
	}
	post("primary-quota", command{}, 401)
	post("start", command{Name: "Other", Confirm: true}, 401)
	post("quota", command{ID: "chatgpt/localmock"}, 401)
	post("quota-start", command{ID: "chatgpt/localmock", Confirm: true}, 401)
	token = s.auth.exchange(Ticket("root"))
	post("primary-quota", command{ID: "chatgpt/localmock"}, 400)
	if body := post("primary-quota", command{}, 200); !strings.Contains(body, `"Plan":"prolite"`) || reads != 1 {
		t.Fatal("primary query authentication or account isolation")
	}
	s.primaryMu.Lock()
	post("primary-quota", command{}, 409)
	s.primaryMu.Unlock()
	post("quota", command{ID: "chatgpt/missing"}, 409)
	for _, action := range []string{"quota-start", "quota-confirm", "quota-refresh", "quota-disconnect"} {
		post(action, command{ID: "chatgpt/localmock"}, 409)
		post(action, command{ID: "chatgpt/missing", Confirm: true}, 409)
	}
	post("quota-confirm", command{ID: "chatgpt/localmock", Confirm: true, Challenge: "stale"}, 409)
	post("quota-refresh", command{ID: "chatgpt/localmock", Confirm: true}, 409)
	if result := post("quota", command{ID: "chatgpt/localmock"}, 200); strings.Contains(result, "target") || strings.Contains(result, "Work") || !strings.Contains(result, `"Status":""`) {
		t.Fatal("quota query should return only the default observation")
	}
	post("start", command{Name: "Other"}, 409)
	post("remove", command{ID: "chatgpt/localmock"}, 409)
	post("check", command{ID: "chatgpt/localmock", Confirm: true}, 409)
	post("start", command{Name: "Work", Confirm: true}, 409)
	post("start", command{ID: "chatgpt/localmock", Confirm: true}, 409)
	post("retry", command{ID: "chatgpt/localmock", Confirm: true}, 409)
	post("models", command{ID: "chatgpt/localmock"}, 409)
	if s.native.Codex == nil {
		t.Fatal("Codex session backend missing")
	}
	if _, _, ok := s.native.Codex.LookupCodex(alias); ok {
		t.Fatal("SIWC-only account routed")
	}
	if len(g.Config().Providers) != 0 || len(g.Config().Routes) != 0 {
		t.Fatal("standalone routes exposed")
	}
	state := post("rename", command{ID: "chatgpt/localmock", Name: "Office"}, 200)
	var snapshot struct {
		Native     integration.Plan
		Revision   string
		PlanQuotas map[string]json.RawMessage
	}
	if !strings.Contains(state, alias) || json.Unmarshal([]byte(state), &snapshot) != nil {
		t.Fatal("account missing from state")
	}
	if snapshot.PlanQuotas == nil || len(snapshot.PlanQuotas) != 0 {
		t.Fatal("expected an empty quota map before the first account request")
	}
	integrate := command{Confirm: true, GatewayRevision: snapshot.Revision, Revision: snapshot.Native.Revision}
	if err := s.execute("integrate", integrate); err != nil {
		t.Fatal(err)
	}
	native, err := os.ReadFile(home.Catalog())
	if err != nil || !strings.Contains(string(native), "Target · Office") || strings.Contains(string(native), "private-") {
		t.Fatal("catalog")
	}
	visible := false
	if err := s.execute("visibility", command{ID: alias, Visible: &visible, Revision: g.Config().Revision}); err != nil {
		t.Fatal(err)
	}
	if err := s.execute("order", command{Order: []string{alias, "native"}, Revision: g.Config().Revision}); err != nil {
		t.Fatal(err)
	}
	if err := s.execute("integrate", integrate); err == nil {
		t.Fatal("accepted stale preview")
	}
	if err := s.execute("restore", command{Confirm: true}); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{path, path + ".bak"} {
		data, err := os.ReadFile(p)
		if err != nil || strings.Contains(string(data), "private-") || strings.Contains(string(data), cipher) {
			t.Fatal("credentials copied to provider configuration")
		}
	}
}
