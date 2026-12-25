package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sync"
	"time"

	"codex-go/internal/admin"
	"codex-go/internal/config"
	"codex-go/internal/filelock"
	"codex-go/internal/integration"
	"codex-go/internal/secure"
)

const webStartupTimeout = 2 * time.Minute

// A login agent may own the TCP port for the entire Keychain prompt. Serialize
// the port probe with startup, not with the lifetime of the running gateway.
func lockWebStartup(dir string) (func(), error) {
	if runtime.GOOS != "darwin" {
		return func() {}, nil
	}
	f, err := filelock.Acquire(filepath.Join(dir, instanceFile+".lock"), webStartupTimeout)
	if errors.Is(err, filelock.ErrBusy) {
		return nil, errors.New("等待后台网关启动超时，请检查 macOS 钥匙串授权提示")
	}
	if err != nil {
		return nil, err
	}
	return sync.OnceFunc(func() { f.Close() }), nil
}

func manageWeb(dir, addr, action string, out output) error {
	// Check for a live listener before trying to decrypt a crash remnant.
	desktop := runtime.GOOS == "darwin" && !out.json && (action == "" || action == "web")
	var key string
	unlock, err := lockWebStartup(dir)
	if err != nil {
		return err
	}
	ln, bindErr := net.Listen("tcp4", addr)
	if bindErr == nil {
		ln.Close()
	}
	unlock()
	if bindErr == nil {
		if action == "stop" {
			out.print("网关未运行", map[string]any{"command": action, "ok": true, "address": addr})
			return nil
		}
	} else {
		if desktop {
			if marker, err := os.ReadFile(filepath.Join(dir, instanceFile)); err == nil {
				if handled, err := requestReopen(addr, string(marker)); handled {
					return err
				}
			}
		}
		key, err = verifiedWebKey(dir, addr)
		if err != nil {
			if !os.IsNotExist(err) {
				return err
			}
			if action != "stop" {
				return errors.New("网关端口已被占用，无法验证 Web 实例")
			}
			if !config.ValidToken(os.Getenv(config.AdminEnv)) {
				return errors.New("端口已占用，未找到当前用户的 Web 实例。独立 API 模式请使用管理密钥执行 stop")
			}
			if err := checkHealth(addr); err != nil {
				return err
			}
			return control(addr, action, out)
		}
	}

	var child *exec.Cmd
	if key == "" || action == "restart" {
		exe, err := os.Executable()
		if err != nil {
			return err
		}
		native, err := integration.NativeHome()
		if err != nil {
			return err
		}
		child = exec.Command(exe, "web", "--foreground", "--tray")
		child.Dir = filepath.Dir(exe)
		child.Env = append(os.Environ(), "CODEX_GO_HOME="+dir, "CODEX_HOME="+string(native))
		background(child)
	}
	if key != "" && (action == "stop" || action == "restart") {
		if err := stopWeb(dir, addr, key); err != nil {
			return err
		}
	}
	if child != nil {
		key, err = startWeb(child, dir, addr, desktop)
		if err != nil || desktop {
			return err
		}
	}
	switch action {
	case "", "web", "web --no-open":
		return presentWeb(addr, key, action != "web --no-open", out)
	case "start":
		if !out.json {
			return nil
		}
	}
	message := "Web 网关已在后台运行，地址 " + addr
	if action == "stop" {
		message = "Web 网关已停止，配置已保留"
	}
	out.print(message, map[string]any{"command": action, "ok": true, "address": addr})
	return nil
}

// Use the same short-lived ticket and authenticated stop operation as the UI.
// RoundTrip never follows redirects and the transport ignores proxy settings.
func stopWeb(dir, addr, key string) error {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	origin := "http://" + addr
	tr := http.Transport{DisableKeepAlives: true}
	var login struct{ Session string }
	post := func(action string, body any, result any) error {
		data, err := json.Marshal(body)
		if err != nil {
			return err
		}
		req, err := http.NewRequestWithContext(ctx, "POST", origin+"/admin/api/"+action, bytes.NewReader(data))
		if err != nil {
			return err
		}
		req.Header.Set("Origin", origin)
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-Codex-Go", "admin")
		req.Header.Set("X-Session", login.Session)
		res, err := tr.RoundTrip(req)
		if err != nil {
			return errors.New("无法连接本机 Web 管理台")
		}
		defer res.Body.Close()
		if res.StatusCode != http.StatusOK {
			return fmt.Errorf("Web 管理操作 %s 失败，HTTP %d，请检查管理台提示", action, res.StatusCode)
		}
		return json.NewDecoder(io.LimitReader(res.Body, 4096)).Decode(result)
	}
	if err := post("login", map[string]string{"Ticket": admin.Ticket(key)}, &login); err != nil {
		return err
	}
	if login.Session == "" {
		return errors.New("未获得管理会话")
	}
	var reply struct{ Stopped bool }
	if err := post("stop", map[string]bool{"Confirm": true}, &reply); err != nil {
		return err
	}
	if !reply.Stopped {
		return errors.New("网关没有确认停机")
	}
	// Shutdown closes the listener before draining requests (up to 10 seconds).
	// Wait for the old instance to finish cleaning up its marker.
	until := time.Now().Add(12 * time.Second)
	for time.Now().Before(until) {
		if _, err := os.Stat(filepath.Join(dir, instanceFile)); os.IsNotExist(err) {
			return nil
		}
		time.Sleep(50 * time.Millisecond)
	}
	return errors.New("等待网关退出超时，请检查 codex-go status")
}

func startWeb(child *exec.Cmd, dir, addr string, desktop bool) (string, error) {
	path := filepath.Join(dir, instanceFile)
	var previous []byte
	if runtime.GOOS == "darwin" {
		// A crash may have left a marker. Don't prompt for its key again.
		previous, _ = os.ReadFile(path)
	}
	// Leave all standard streams disconnected. No login URL goes to the caller.
	if err := child.Start(); err != nil {
		return "", fmt.Errorf("无法启动后台网关：%w", err)
	}
	done := make(chan error, 1)
	go func() { done <- child.Wait() }()

	var key string
	if runtime.GOOS == "darwin" {
		// Let the gateway finish interactive approval before checking readiness.
		marker, err := waitWebMarker(path, previous, done)
		if err != nil {
			return "", err
		}
		if desktop {
			if handled, err := requestReopen(addr, string(marker)); handled {
				return "", err
			}
			return "", errors.New("未找到新网关的本机管理入口，请从菜单栏打开管理台")
		}
		key, err = secure.Open("web/"+addr, string(marker))
		if err != nil {
			return "", fmt.Errorf("无法读取新网关的实例密钥：%w", err)
		}
	}

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	for {
		select {
		case err := <-done:
			// A duplicate macOS child can also exit after we read the marker.
			// Still require the live gateway to pass both checks below.
			if runtime.GOOS == "darwin" && err == nil {
				continue
			}
			return "", errors.New("后台网关提前退出，请运行 codex-go web --foreground 检查启动错误")
		case <-ctx.Done():
			return "", errors.New("后台网关启动超时，请检查 codex-go status")
		case <-time.After(75 * time.Millisecond):
			candidate := key
			if candidate == "" {
				var err error
				candidate, err = readWebKey(dir, addr)
				if err != nil {
					continue
				}
			}
			if verify("http://"+addr+"/admin", candidate) && checkHealth(addr) == nil {
				return candidate, nil
			}
		}
	}
}

// serveWeb publishes a fresh, encrypted marker atomically after Keychain access.
func waitWebMarker(path string, previous []byte, done <-chan error) ([]byte, error) {
	timer := time.NewTimer(webStartupTimeout)
	defer timer.Stop()
	tick := time.NewTicker(75 * time.Millisecond)
	defer tick.Stop()
	for {
		select {
		case err, ok := <-done:
			// Two launchers may both have probed a free port. A duplicate
			// child exits successfully only after verifying the winner.
			if ok && err == nil {
				return os.ReadFile(path)
			}
			return nil, errors.New("后台网关提前退出，请检查钥匙串访问权限，或运行 codex-go web --foreground 查看原因")
		case <-timer.C:
			return nil, errors.New("等待后台网关启动超时，请检查 macOS 钥匙串授权提示。若菜单栏已有 codex-go 图标，请从菜单中选择「打开管理台」")
		case <-tick.C:
			b, err := os.ReadFile(path)
			if err == nil && !bytes.Equal(b, previous) {
				return b, nil
			}
		}
	}
}
