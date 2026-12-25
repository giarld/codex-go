// Package quota manages isolated linked logins and reads primary usage
// through the official Codex app-server. Only linked profiles can sign in.
package quota

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"
)

var errCLI = errors.New("无法读取 Codex 登录状态，请检查 Codex 版本和系统凭据库，或重新登录")
var errLogin = errors.New("Codex 登录未完成，请检查浏览器授权和系统凭据库后重试")

type client interface {
	call(string, any, any) error
	wait(string) error
	close()
}

type rpc struct {
	cmd     *exec.Cmd
	stdin   io.WriteCloser
	out     *bufio.Scanner
	id      int
	primary bool
	broken  bool
}

func findCLI() string {
	if desktop := desktopCLI(); desktop != "" {
		if f, err := os.Stat(desktop); err == nil && f.Mode().IsRegular() {
			return desktop
		}
	}
	if name, err := exec.LookPath("codex"); err == nil && filepath.IsAbs(name) {
		return name
	}
	return ""
}

func launch(ctx context.Context, home string) (client, error) {
	exe := findCLI()
	if exe == "" {
		return nil, errors.New("未找到官方 Codex，请安装 Codex 桌面版或 CLI")
	}
	return launchCLI(ctx, exe, home)
}

func launchCLI(ctx context.Context, exe, home string) (client, error) {
	return startCLI(ctx, exe, home, false)
}

func appServerCommand(ctx context.Context, exe, home string, primary bool) *exec.Cmd {
	args := []string{"app-server", "--listen", "stdio://", "-c", "model_provider=\"openai\"",
		"-c", "chatgpt_base_url=\"https://chatgpt.com/backend-api\"",
		"-c", "check_for_update_on_startup=false", "-c", "analytics.enabled=false",
		"-c", "features.plugins=false"}
	env := []string{"CODEX_HOME=" + home}
	if primary {
		// Respect the client's credential store and OS profile. Never pass
		// provider keys, and keep discovery off the mixed-model gateway.
		args = append(args, "-c", "openai_base_url=\"https://chatgpt.com/backend-api/codex\"")
	} else {
		args = append(args, "-c", "cli_auth_credentials_store=\"keyring\"")
	}
	for _, key := range []string{"HOME", "USERPROFILE"} {
		value := home
		// macOS looks up the default Keychain relative to HOME. Keep the
		// user's HOME while CODEX_HOME and the working directory stay isolated.
		if primary || (runtime.GOOS == "darwin" && key == "HOME") {
			value = os.Getenv(key)
		}
		if value != "" {
			env = append(env, key+"="+value)
		}
	}
	cmd := exec.CommandContext(ctx, exe, args...)
	hideConsole(cmd)
	cmd.Dir = home
	cmd.Env = env
	for _, k := range []string{"PATH", "SystemRoot", "WINDIR", "TEMP", "TMP", "PATHEXT", "ComSpec", "LANG", "LOCALAPPDATA", "APPDATA", "HTTPS_PROXY", "HTTP_PROXY", "NO_PROXY", "ALL_PROXY", "SSL_CERT_FILE"} {
		if v, ok := os.LookupEnv(k); ok {
			cmd.Env = append(cmd.Env, k+"="+v)
		}
	}
	return cmd
}

func startCLI(ctx context.Context, exe, home string, primary bool) (client, error) {
	if !filepath.IsAbs(home) {
		return nil, errCLI
	}
	return connectCLI(appServerCommand(ctx, exe, home, primary), primary)
}

func connectCLI(cmd *exec.Cmd, primary bool) (client, error) {
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, errCLI
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		stdin.Close()
		return nil, errCLI
	}
	if cmd.Start() != nil {
		stdin.Close()
		out.Close()
		return nil, errCLI
	}
	c := &rpc{cmd: cmd, stdin: stdin, out: bufio.NewScanner(out), primary: primary}
	c.out.Buffer(make([]byte, 4096), 2<<20)
	info := map[string]string{"name": "codex_go_quota", "title": "codex-go", "version": "1.0"}
	if c.call("initialize", map[string]any{"clientInfo": info}, nil) != nil || json.NewEncoder(stdin).Encode(map[string]string{"method": "initialized"}) != nil {
		c.close()
		return nil, errCLI
	}
	return c, nil
}
func (c *rpc) close() {
	_ = c.stdin.Close()
	timer := time.AfterFunc(2*time.Second, func() { _ = c.cmd.Process.Kill() })
	defer timer.Stop()
	_ = c.cmd.Wait()
}

type message struct {
	ID            int
	Method        string
	Error, Result json.RawMessage
	Params        struct {
		LoginID string
		Success bool
	}
}

func (c *rpc) read() (message, error) {
	for c.out.Scan() {
		var msg message
		line := c.out.Bytes()
		err := json.Unmarshal(line, &msg)
		clear(line) // A retained worker must not keep the previous token in its scanner.
		if err != nil {
			continue
		}
		if msg.Method != "" && msg.ID != 0 {
			// Never approve prompts or tools in account and discovery sessions.
			return message{}, errCLI
		}
		return msg, nil
	}
	c.broken = true
	return message{}, errCLI
}
func (c *rpc) call(method string, params, target any) error {
	if c.primary && method != "initialize" && method != "account/read" && method != "account/rateLimits/read" {
		return errCLI
	}
	switch method {
	case "initialize", "model/list", "getAuthStatus", "account/login/start", "account/login/cancel", "account/read", "account/rateLimits/read", "account/logout":
	default:
		return errCLI
	}
	c.id++
	if json.NewEncoder(c.stdin).Encode(map[string]any{"method": method, "params": params, "id": c.id}) != nil {
		c.broken = true
		return errCLI
	}
	for {
		msg, err := c.read()
		if err != nil {
			return err
		}
		if msg.ID != c.id {
			continue
		}
		if len(msg.Error) > 0 && string(msg.Error) != "null" || len(msg.Result) == 0 {
			return errCLI
		}
		if target != nil && json.Unmarshal(msg.Result, target) != nil {
			return errCLI
		}
		return nil
	}
}
func (c *rpc) wait(id string) error {
	for {
		msg, err := c.read()
		if err != nil {
			return errLogin
		}
		if msg.Method != "account/login/completed" || msg.Params.LoginID != id {
			continue
		}
		if !msg.Params.Success {
			return errLogin
		}
		return nil
	}
}

func validLoginURL(raw string) bool {
	u, err := url.Parse(raw)
	return err == nil && u.Scheme == "https" && u.User == nil && u.Fragment == "" && strings.EqualFold(u.Host, "auth.openai.com") && u.Path == "/oauth/authorize" && u.RawPath == ""
}
