package main

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"codex-go/configs"
	"codex-go/internal/secure"
)

func TestUnverifiedListener(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("CODEX_GO_ADMIN_TOKEN", strings.Repeat("x", 48))
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "GET" || r.Header.Get("Authorization") != "" || r.Header.Get("X-Session") != "" {
			t.Error("unexpected control request to unverified listener")
		}
		http.NotFound(w, r)
	}))
	defer other.Close()
	addr := other.Listener.Addr().String()
	check := func() {
		t.Helper()
		for _, action := range []string{"start", "stop", "restart", "web"} {
			if manageWeb(dir, addr, action, output{}) == nil {
				t.Fatalf("%s accepted an unrelated listener", action)
			}
		}
	}
	check()
	// Never initialize the user's login Keychain from a test binary.
	marker := "invalid"
	if runtime.GOOS == "windows" {
		var err error
		if marker, err = secure.Seal("web/"+addr, "synthetic"); err != nil {
			t.Fatal(err)
		}
	} else if verify(other.URL+"/admin", "synthetic") {
		t.Fatal("accepted invalid proof")
	}
	if err := os.WriteFile(filepath.Join(dir, instanceFile), []byte(marker), 0600); err != nil {
		t.Fatal(err)
	}
	check()
}

func TestNativePreview(t *testing.T) {
	dir := t.TempDir()
	official := t.TempDir()
	t.Setenv("CODEX_GO_HOME", dir)
	t.Setenv("CODEX_HOME", official)
	original := []byte("model_provider = 'openai'\n# keep\n")
	existing := filepath.Join(official, "config.toml")
	if err := os.WriteFile(existing, original, 0600); err != nil {
		t.Fatal(err)
	}
	out := output{json: true}
	if err := run("init", out); err != nil {
		t.Fatal(err)
	}
	if err := run("init", out); err == nil {
		t.Fatal("overwritten config")
	}
	if err := os.WriteFile(filepath.Join(official, "models_cache.json"), []byte(`{"models":[{"slug":"native"}]}`), 0600); err != nil {
		t.Fatal(err)
	}
	if err := run("integrate --dry-run", out); err != nil {
		t.Fatal(err)
	}
	// Exercise the same preview after the first provider is configured.
	sample := string(configs.Example) + strings.Replace(string(configs.LegacyProviders), "enabled = false", "enabled = true", 1)
	if err := os.WriteFile(filepath.Join(dir, "config.toml"), []byte(sample), 0600); err != nil {
		t.Fatal(err)
	}
	if err := run("integrate --dry-run", out); err != nil {
		t.Fatal(err)
	}
	check, _ := os.ReadFile(existing)
	files, _ := os.ReadDir(official)
	if len(files) != 2 || !bytes.Equal(check, original) {
		t.Fatal("official home modified")
	}
}
