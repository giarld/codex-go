package config

import (
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"codex-go/configs"

	"github.com/pelletier/go-toml/v2"
)

func TestConfig(t *testing.T) {
	file := filepath.Join(t.TempDir(), "config.toml")
	load := func(b string) (*Config, error) {
		t.Helper()
		if err := os.WriteFile(file, []byte(b), 0600); err != nil {
			t.Fatal(err)
		}
		return Load(file)
	}
	example := string(configs.Example)
	c, err := load(example)
	if err != nil || len(c.Routes) != 0 || len(c.Providers) != 0 {
		t.Fatalf("starter configuration must have no providers or routes: %v", err)
	}
	sample := example + strings.Replace(string(configs.LegacyProviders), "enabled = false", "enabled = true", 1)
	c, err = load(sample)
	if err != nil || len(c.Providers) != 1 || len(c.Routes) != 1 || c.Routes["echo/astra"].Model.ID != "gpt-6.3-astra" {
		t.Fatal(err)
	}
	t.Setenv(TokenEnv, strings.Repeat("a", 40))
	t.Setenv(AdminEnv, "")
	t.Setenv("ECHO_LITELLM_KEY", "")
	if _, err := c.Secrets(); err == nil {
		t.Fatal("missing key accepted")
	}
	t.Setenv("ECHO_LITELLM_KEY", "fake")
	if _, err := c.Secrets(); err != nil {
		t.Fatal(err)
	}
	for _, pair := range [][2]string{{"127.0.0.1", "0.0.0.0"}, {"ECHO_LITELLM_KEY", "OpenAI_API_KEY"}, {"ECHO_LITELLM_KEY", "codex_go_TOKEN"}, {"default_effort = \"medium\"", "default_effort = \"ultra\""}, {"echo.example.invalid", "127.0.0.1"}, {"https://", "http://"}, {"https://", "https://user@"}, {"echo.example.invalid", "169.254.169.254"}, {"port =", "typo ="}, {"[providers.echo]", "[providers.openai]"}, {"api_key_env", "api_key"}} {
		if _, err := load(strings.Replace(sample, pair[0], pair[1], 1)); err == nil {
			t.Errorf("accepted change %v", pair)
		}
	}
	if _, err := load(sample + "\n[[providers.echo.models]]\nenabled=true\nid='x'\nalias='astra'"); err == nil {
		t.Fatal("duplicate alias")
	}
	if _, err := load("token='test-secret"); err == nil || strings.Contains(err.Error(), "test-secret") {
		t.Fatal("diagnostic exposed a secret")
	}
}

func TestLegacyProviders(t *testing.T) {
	raw := string(configs.Example) + string(configs.LegacyProviders)
	var old File
	if err := toml.Unmarshal([]byte(raw), &old); err != nil || len(old.Providers) != 3 {
		t.Fatalf("invalid legacy fixture: %v", err)
	}
	saved, err := toml.Marshal(old)
	if err != nil {
		t.Fatal(err)
	}
	for _, data := range [][]byte{[]byte(raw), saved} {
		c, err := Parse(data)
		if err != nil || len(c.Providers) != 0 || c.Revision != Revision(data) {
			t.Fatalf("legacy placeholders remained or revision changed: %v", err)
		}
	}
	for _, edit := range []struct{ from, to, id string }{
		{"echo.example.invalid", "custom.example.org", "echo"},
		{"ToToken", "My service", "to-token"},
		{"X567_API_KEY", "MY_KEY", "x567"},
		{"priority = 10", "priority = 11", "echo"},
		{"[providers.x567]", "[providers.x567]\nprotected_key = 'synthetic'", "x567"},
	} {
		c, err := Parse([]byte(strings.Replace(raw, edit.from, edit.to, 1)))
		if err != nil || len(c.Providers) != 1 || c.Providers[edit.id].Name == "" {
			t.Fatalf("lost customized %s after editing %q: %v", edit.id, edit.from, err)
		}
	}
}

func TestDialPolicy(t *testing.T) {
	p := Provider{}
	for _, a := range []string{"::1", "10.0.0.5", "169.254.169.254", "::ffff:127.0.0.1", "fd00::1", "0.0.0.0", "224.0.0.1", "100.100.100.200", "64:ff9b::7f00:1"} {
		if p.Allowed(netip.MustParseAddr(a), false) {
			t.Errorf("allowed %s", a)
		}
	}
	p.AllowHTTP = true
	p.AllowPrivate = true
	if !p.Allowed(netip.MustParseAddr("192.168.1.5"), true) || p.Allowed(netip.MustParseAddr("1.1.1.1"), true) || p.Allowed(netip.MustParseAddr("127.0.0.1"), false) {
		t.Fatal("unsafe private access")
	}
}
