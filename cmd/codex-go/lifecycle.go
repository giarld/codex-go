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
	"time"

	"codex-go/internal/admin"
	"codex-go/internal/config"
	"codex-go/internal/integration"
)

func manageWeb(dir, addr, action string, out output) error {
	key, err := verifiedWebKey(dir, addr)
	if err != nil {
		// A crash can leave a stale marker. Only start fresh if the port is free.
		ln, bindErr := net.Listen("tcp4", addr)
		if bindErr == nil {
			ln.Close()
			if action == "stop" {
				out.print("网关未运行", map[string]any{"command": action, "ok": true, "address": addr})
				return nil
			}
		} else if !os.IsNotExist(err) {
			return err
		} else if action == "stop" && config.ValidToken(os.Getenv(config.AdminEnv)) {
			if err := checkHealth(addr); err != nil {
				return err
			}
			return control(addr, action, out)
		} else if action == "stop" {
			return errors.New("端口已占用，未找到当前用户的 Web 实例。独立 API 模式请使用管理密钥执行 stop")
		} else {
			return errors.New("网关端口已被占用，无法验证 Web 实例")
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
		key, err = startWeb(child, dir, addr)
		if err != nil {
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

func startWeb(child *exec.Cmd, dir, addr string) (string, error) {
	// Leave all standard streams disconnected. No login URL goes to the caller.
	if err := child.Start(); err != nil {
		return "", fmt.Errorf("无法启动后台网关：%w", err)
	}
	done := make(chan error, 1)
	go func() { done <- child.Wait() }()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	for {
		select {
		case <-done:
			return "", errors.New("后台网关提前退出，请运行 codex-go web --foreground 检查启动错误")
		case <-ctx.Done():
			return "", errors.New("后台网关启动超时，请检查 codex-go status")
		case <-time.After(75 * time.Millisecond):
			if key, err := verifiedWebKey(dir, addr); err == nil && checkHealth(addr) == nil {
				return key, nil
			}
		}
	}
}
