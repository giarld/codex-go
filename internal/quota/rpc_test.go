package quota

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestIsolatedLoginURL(t *testing.T) {
	exe := os.Getenv("CODEX_GO_TEST_CLIENT")
	if exe == "" {
		t.Skip("opt-in isolated CLI check")
	}
	if !filepath.IsAbs(exe) {
		t.Fatal("expected absolute CLI")
	}
	for _, key := range []string{"HTTP_PROXY", "HTTPS_PROXY", "ALL_PROXY"} {
		t.Setenv(key, "http://127.0.0.1:1")
	}
	t.Setenv("NO_PROXY", "localhost,127.0.0.1")
	dir := t.TempDir()
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	c, err := launchCLI(ctx, exe, dir)
	if err != nil {
		t.Fatal(err)
	}
	defer c.close()
	if _, err := readAccount(c); err == nil {
		t.Fatal("inherited a logged-in identity")
	}
	var r struct{ Type, LoginID, AuthURL string }
	if c.call("account/login/start", map[string]string{"type": "chatgpt"}, &r) != nil || !validLoginURL(r.AuthURL) || r.LoginID == "" || r.Type != "chatgpt" {
		t.Fatal("no valid login URL")
	}
	var result struct{ Status string }
	if c.call("account/login/cancel", map[string]string{"loginId": r.LoginID}, &result) != nil || result.Status != "canceled" {
		t.Fatal("cancel failed")
	}
	if c.call("account/logout", nil, nil) != nil {
		t.Fatal("logout of isolated session failed")
	}
	if c.call("turn/start", nil, nil) == nil {
		t.Fatal("unexpected inference")
	}
}

func TestLoginOrigin(t *testing.T) {
	for _, raw := range []string{"file:///login", "https://auth.openai.com:404/oauth/authorize", "https://auth.openai.com@example.org/oauth/authorize", "https://auth.openai.com/oauth/authorize%2F"} {
		if validLoginURL(raw) {
			t.Fatal("bad URL accepted")
		}
	}
}
