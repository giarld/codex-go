package quota

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

type primaryFixture struct {
	*fakeCLI
	kind  string
	calls []string
}

func (f *primaryFixture) call(method string, params, target any) error {
	f.calls = append(f.calls, method)
	switch method {
	case "account/read":
		if params.(map[string]bool)["refreshToken"] {
			panic("proactive refresh")
		}
		b, _ := json.Marshal(map[string]account{"account": {Type: f.kind, PlanType: "plus", Email: "secret@example.test", WorkspaceName: "private-workspace"}})
		return json.Unmarshal(b, target)
	case "account/rateLimits/read":
		return f.fakeCLI.call(method, params, target)
	default:
		panic("not read-only")
	}
}
func TestPrimarySnapshot(t *testing.T) {
	f := &primaryFixture{fakeCLI: &fakeCLI{quotaPlan: "promax", accountID: "private-id"}, kind: "chatgpt"}
	p, err := primarySnapshot(f)
	if err != nil || p.Plan != "promax" || p.Limits == nil || *p.Limits.Primary.Used != 13.5 || *p.Limits.Secondary.Used != 100 || *p.Limits.Balance != 0 || strings.Join(f.calls, ",") != "account/rateLimits/read" {
		t.Fatal("missing data or unexpected account call")
	}
	b, _ := json.Marshal(p)
	if strings.Contains(string(b), "private") || strings.Contains(string(b), "secret") {
		t.Fatal("leaked primary identity")
	}
	f.quotaPlan = ""
	p, err = primarySnapshot(f)
	if err != nil || p.Plan != "plus" || p.Limits == nil {
		t.Fatal("missing account fallback")
	}
	f.noUsage = true
	p, err = primarySnapshot(f)
	if err != nil || p.Plan != "plus" || p.Error == "" || p.Limits != nil {
		t.Fatal("missing plan or stale primary limits on failure")
	}
	for _, kind := range []string{"", "apiKey"} {
		f.kind = kind
		if p, err = primarySnapshot(f); err == nil || p.Plan != "" || p.Limits != nil {
			t.Fatal("invalid login or cached primary data")
		}
	}
}

func TestPrimaryIsolation(t *testing.T) {
	c := &rpc{primary: true}
	for _, method := range []string{"account/login/start", "account/login/cancel", "account/logout", "getAuthStatus", "turn/start", "model/list"} {
		if c.call(method, nil, nil) == nil {
			t.Fatal(method)
		}
	}
	home := t.TempDir()
	t.Setenv("OPENAI_API_KEY", "forbidden-api-key")
	t.Setenv("CODEX_HOME", t.TempDir())
	cmd := appServerCommand(t.Context(), "codex", home, true)
	args, env := strings.Join(cmd.Args, " "), strings.Join(cmd.Env, "\n")
	if strings.Contains(args, "cli_auth_credentials_store") || !strings.Contains(args, "https://chatgpt.com/backend-api") || strings.Contains(env, "forbidden-api-key") || !strings.Contains(env, "CODEX_HOME="+home+"\n") || cmd.Dir != home {
		t.Fatal("wrong desktop profile or environment")
	}
}

func TestPrimaryLocalCLI(t *testing.T) {
	exe := os.Getenv("CODEX_GO_TEST_CLIENT")
	if exe == "" {
		t.Skip("opt-in local CLI")
	}
	dir := t.TempDir()
	t.Setenv("HOME", dir)
	t.Setenv("USERPROFILE", dir)
	for _, key := range []string{"HTTP_PROXY", "HTTPS_PROXY", "ALL_PROXY"} {
		t.Setenv(key, "http://127.0.0.1:1")
	}
	t.Setenv("NO_PROXY", "localhost,127.0.0.1")
	var calls atomic.Int32
	local := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/statsig/bootstrap") {
			http.NotFound(w, r)
			return
		}
		if r.Method != "GET" {
			t.Errorf("unexpected non-GET request %s %s", r.Method, r.URL.Path)
			http.Error(w, "unexpected", 400)
			return
		}
		if !strings.HasSuffix(r.URL.Path, "/usage") {
			http.NotFound(w, r)
			return
		}
		if r.Header.Get("Authorization") != "Bearer fake-native-only" {
			t.Error("wrong test identity")
		}
		calls.Add(1)
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"account_id":"mock-account","plan_type":"plus","rate_limit":{"allowed":true,"limit_reached":false,"primary_window":{"used_percent":37,"limit_window_seconds":18000,"reset_after_seconds":2500,"reset_at":2000000000}}}`)
	}))
	defer local.Close()
	claims := base64.RawURLEncoding.EncodeToString([]byte(`{"email":"synthetic@example.test","https://api.openai.com/auth":{"chatgpt_plan_type":"plus","chatgpt_account_id":"mock-account"}}`))
	auth := fmt.Sprintf(`{"auth_mode":"chatgpt","tokens":{"id_token":"test.%s.test","access_token":"fake-native-only","refresh_token":"unused-test","account_id":"mock-account"},"last_refresh":%q}`, claims, time.Now().UTC().Format(time.RFC3339))
	config := "cli_auth_credentials_store='file'\n"
	files := map[string]string{"auth.json": auth, "config.toml": config}
	for name, body := range files {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
	}
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	cmd := appServerCommand(ctx, exe, dir, true)
	for i, arg := range cmd.Args {
		if strings.HasPrefix(arg, "chatgpt_base_url=") {
			cmd.Args[i] = fmt.Sprintf("chatgpt_base_url=%q", local.URL+"/mock")
		}
		if strings.HasPrefix(arg, "openai_base_url=") {
			cmd.Args[i] = fmt.Sprintf("openai_base_url=%q", local.URL+"/mock/codex")
		}
	}
	c, err := connectCLI(cmd, true)
	if err != nil {
		t.Fatal(err)
	}
	p, err := primarySnapshot(c)
	c.close()
	if err != nil || calls.Load() != 1 || p.Plan != "plus" || p.Limits == nil || p.Limits.Primary == nil || *p.Limits.Primary.Used != 37 {
		t.Fatalf("local account read: err=%v usageCalls=%d plan=%q limits=%v", err, calls.Load(), p.Plan, p.Limits != nil)
	}
	for name, body := range files {
		if b, err := os.ReadFile(filepath.Join(dir, name)); err != nil || string(b) != body {
			t.Fatalf("modified %s", name)
		}
	}
}
