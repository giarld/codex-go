package main

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"codex-go/configs"
	"codex-go/internal/config"
	"codex-go/internal/integration"
	"codex-go/internal/startup"
)

// TestExecutable runs the built binary end-to-end with temporary homes, a
// fresh loopback port and a local mock. It never connects to a real provider.
func TestExecutable(t *testing.T) {
	exe := os.Getenv("CODEX_GO_TEST_EXE")
	if exe == "" {
		t.Skip("set CODEX_GO_TEST_EXE to a locally built gateway")
	}
	dir, official := t.TempDir(), t.TempDir()
	t.Setenv("CODEX_GO_HOME", dir)
	t.Setenv("CODEX_HOME", official)
	token := rand.Text() + rand.Text()
	t.Setenv("CODEX_GO_TOKEN", token)
	t.Setenv("CODEX_GO_ADMIN_TOKEN", rand.Text()+rand.Text())
	t.Setenv("ECHO_LITELLM_KEY", "synthetic-upstream")
	var calls atomic.Int32
	mock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.Header.Get("Authorization") != "Bearer synthetic-upstream" {
			t.Error("upstream auth")
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"model":"gpt-6.3-astra","usage":{"input_tokens":17,"output_tokens":9,"input_tokens_details":{"cached_tokens":8}}}`)
	}))
	defer mock.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	runCLI := func(args ...string) string {
		t.Helper()
		b, err := exec.CommandContext(ctx, exe, append(args, "--json")...).Output()
		if err != nil || !json.Valid(b) {
			t.Fatalf("%v failed %v %q", args, err, b)
		}
		return string(b)
	}
	runCLI("init")
	path := filepath.Join(dir, "config.toml")
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(b, configs.Example) || strings.TrimSpace(runCLI("provider", "list")) != "[]" {
		t.Fatal("init must create an empty provider list")
	}
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	port := ln.Addr().(*net.TCPAddr).Port
	ln.Close()
	cfg := string(b) + strings.Replace(string(configs.LegacyProviders), "enabled = false", "enabled = true", 1)
	cfg = strings.NewReplacer("10101", fmt.Sprint(port), "https://echo.example.invalid", mock.URL, "allow_loopback = false", "allow_loopback = true", "allow_http = false", "allow_http = true").Replace(cfg)
	if err = os.WriteFile(path, []byte(cfg), 0600); err != nil {
		t.Fatal(err)
	}
	runCLI("doctor")
	runCLI("models", "list")
	runCLI("provider", "list")
	runCLI("models", "refresh")
	cmd := exec.CommandContext(ctx, exe, "start", "--api", "--json")
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err = cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() {
		if cmd.ProcessState == nil {
			cancel()
			_ = cmd.Wait()
		}
	}()
	line, err := bufio.NewReader(out).ReadString('\n')
	if err != nil || !strings.Contains(line, addr) {
		t.Fatal("start failed", line, err)
	}
	runCLI("status")
	if err := exec.CommandContext(ctx, exe, "restart", "--json").Run(); err == nil {
		t.Fatal("restart replaced an independent API service")
	}
	client := &http.Client{Timeout: 4 * time.Second, Transport: &http.Transport{DisableKeepAlives: true}}
	ask := func(model string, want int) {
		t.Helper()
		r, _ := http.NewRequestWithContext(ctx, "POST", "http://"+addr+"/v1/responses", strings.NewReader(`{"model":"`+model+`","input":"synthetic"}`))
		r.Header.Set("Authorization", "Bearer "+token)
		r.Header.Set("Content-Type", "application/json")
		res, err := client.Do(r)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		body, _ := io.ReadAll(res.Body)
		if res.StatusCode != want || want == 200 && !strings.Contains(string(body), model) {
			t.Fatalf("response %d %s", res.StatusCode, body)
		}
	}
	ask("gpt-6.3-astra", 400)
	ask("echo/astra", 200)
	if !strings.Contains(runCLI("stats"), `"input_tokens":17`) {
		t.Fatal("missing usage")
	}
	if err = os.WriteFile(path, []byte(strings.Replace(cfg, `alias = "astra"`, `alias = "next"`, 1)), 0600); err != nil {
		t.Fatal(err)
	}
	runCLI("reload")
	ask("echo/astra", 400)
	ask("echo/next", 200)
	if stats := runCLI("stats"); !strings.Contains(stats, `"cached_tokens":16`) || !strings.Contains(stats, `"cache_input_tokens":34`) {
		t.Fatal("missing cache usage across reload")
	}
	human, err := exec.CommandContext(ctx, exe, "stats").Output()
	if err != nil || !bytes.Contains(human, []byte("缓存命中率 47.1%")) || !bytes.Contains(human, []byte("Token 52")) {
		t.Fatalf("missing CLI totals: %s (%v)", human, err)
	}
	runCLI("stop")
	if err := cmd.Wait(); err != nil {
		t.Fatal(err)
	}
	if calls.Load() != 2 {
		t.Fatal("unexpected outbound count")
	}
	if files, err := os.ReadDir(official); err != nil || len(files) != 0 {
		t.Fatal("wrote to official home")
	}
}

func TestWebCommands(t *testing.T) {
	exe := os.Getenv("CODEX_GO_TEST_EXE")
	if runtime.GOOS == "darwin" && os.Getenv("CGO_ENABLED") != "0" {
		// Only the isolated binary may access Keychain Services during tests.
		exe = filepath.Join(t.TempDir(), "codex-go")
		cmd := exec.CommandContext(t.Context(), "go", "build", "-tags", "codexgo_testkeychain", "-o", exe, ".")
		if b, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("build isolated gateway: %v: %s", err, b)
		}
	} else if exe == "" || runtime.GOOS != "windows" {
		t.Skip("requires macOS with cgo or Windows with CODEX_GO_TEST_EXE")
	}
	dir, native := t.TempDir(), t.TempDir()
	t.Setenv("CODEX_GO_HOME", dir)
	t.Setenv("CODEX_HOME", native)
	t.Setenv("CODEX_GO_NO_TRAY", "1")
	t.Setenv("CODEX_GO_TOKEN", "")
	t.Setenv("CODEX_GO_ADMIN_TOKEN", "")
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	port := ln.Addr().(*net.TCPAddr).Port
	ln.Close()
	path := filepath.Join(dir, "config.toml")
	cfg := bytes.Replace(configs.Example, []byte("10101"), []byte(fmt.Sprint(port)), 1)
	for file, b := range map[string][]byte{
		path:                                 cfg,
		filepath.Join(native, "config.toml"): []byte("model = 'native'\n"),
		filepath.Join(native, "models_cache.json"): []byte(`{"models":[{"slug":"native","visibility":"list"}]}`),
	} {
		if err := os.WriteFile(file, b, 0600); err != nil {
			t.Fatal(err)
		}
	}
	c, err := config.Load(path)
	if err != nil {
		t.Fatal(err)
	}
	home := integration.Home(native)
	preview, err := home.Inspect(c)
	if err != nil {
		t.Fatal(err)
	}
	active, err := home.Apply(c, preview.Revision)
	if err != nil {
		t.Fatal(err)
	}
	cli := func(action string) {
		t.Helper()
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		b, err := exec.CommandContext(ctx, exe, action, "--json").Output()
		var reply struct {
			Command, Address, URL string
			OK                    bool
		}
		if err != nil || json.Unmarshal(b, &reply) != nil || !reply.OK || reply.Command != action || reply.Address != addr || reply.URL != "" {
			t.Fatalf("bad %s response: %v", action, err)
		}
	}
	defer func() {
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		_ = exec.CommandContext(ctx, exe, "stop").Run()
	}()
	// Let the CLI perform the challenge. The separate Go test process must
	// never request access to an item owned by the gateway executable.
	instance := func() string {
		t.Helper()
		b, err := os.ReadFile(filepath.Join(dir, instanceFile))
		if err != nil || len(b) == 0 {
			t.Fatalf("missing instance: %v", err)
		}
		return string(b)
	}
	quietStart := func() {
		t.Helper()
		ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
		defer cancel()
		b, err := exec.CommandContext(ctx, exe, "start").CombinedOutput()
		if err != nil || len(b) != 0 {
			t.Fatalf("expected silent start without tokens, error %v, output bytes %d", err, len(b))
		}
	}
	quietStart()
	before := instance()
	quietStart()
	cli("start")
	for _, args := range [][]string{{"--json"}, {"web", "--json"}, {"web", "--no-open"}} {
		ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
		b, err := exec.CommandContext(ctx, exe, args...).Output()
		cancel()
		if err != nil || !bytes.Contains(b, []byte("http://"+addr+"/admin#")) {
			t.Fatalf("missing management link for %v: %v", args, err)
		}
	}
	if instance() != before {
		t.Fatal("start or web replaced an existing instance")
	}
	cli("restart")
	if instance() == before {
		t.Fatal("expected a new verified Web instance")
	}
	cli("status")
	// Even a valid, decryptable marker from the previous process must not
	// authorize management of the new listener at the same address.
	current := instance()
	file := filepath.Join(dir, instanceFile)
	if err := config.WriteAtomic(file, []byte(before)); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 8*time.Second)
	err = exec.CommandContext(ctx, exe, "stop", "--json").Run()
	cancel()
	if restoreErr := config.WriteAtomic(file, []byte(current)); restoreErr != nil {
		t.Fatal(restoreErr)
	}
	if err == nil {
		t.Fatal("accepted stale Web credentials")
	}
	cli("status")
	cli("stop")
	if _, err := os.Stat(filepath.Join(dir, instanceFile)); !os.IsNotExist(err) {
		t.Fatal("stop returned before cleanup")
	}
	cli("stop")
	cli("restart")
	cli("stop")
	// Simulate OS login directly without registering a real startup item.
	loginCtx, cancelLogin := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancelLogin()
	login := func() *exec.Cmd {
		cmd := exec.CommandContext(loginCtx, exe, startup.LoginFlag, dir, native)
		if runtime.GOOS == "windows" {
			cmd.Env = append(os.Environ(), "CODEX_GO_HOME="+t.TempDir(), "CODEX_HOME="+t.TempDir())
		}
		return cmd
	}
	first := login()
	var stdout bytes.Buffer
	first.Stdout = &stdout
	if err := first.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() {
		if first.ProcessState == nil {
			cancelLogin()
			_ = first.Wait()
		}
	}()
	for checkHealth(addr) != nil {
		if loginCtx.Err() != nil {
			t.Fatal("login did not start gateway")
		}
		time.Sleep(50 * time.Millisecond)
	}
	original := instance()
	if b, err := login().CombinedOutput(); err != nil || len(b) != 0 || instance() != original {
		t.Fatalf("duplicate login should reuse the gateway silently: %v, %d output bytes", err, len(b))
	}
	cli("stop")
	if err := first.Wait(); err != nil || stdout.Len() != 0 {
		t.Fatalf("login gateway exit: %v, %d output bytes", err, stdout.Len())
	}
	if final, err := home.Inspect(c); err != nil || !final.Active || final.Revision != active.Revision {
		t.Fatal("Web lifecycle changed native integration", err)
	}
	if b, err := os.ReadFile(path); err != nil || !bytes.Equal(b, cfg) {
		t.Fatal("Web lifecycle changed gateway config", err)
	}
}
