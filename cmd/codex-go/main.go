package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"maps"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"

	"codex-go/configs"
	"codex-go/internal/catalog"
	"codex-go/internal/config"
	"codex-go/internal/integration"
	"codex-go/internal/proxy"
	"codex-go/internal/startup"
	"codex-go/internal/subscription"
)

const version = "0.6.12"
const usage = `codex-go [--json] <命令>
  init             创建独立示例配置，不覆盖现有文件
  doctor           离线检查配置和密钥
  provider list    列出供应商
  models list      列出有效路由
  models refresh   生成独立的 Codex 目录文件
  web              后台启动或复用网关，打开管理台（默认）
  web --no-open    后台启动或复用网关，只打印一次性管理链接
  web --foreground 前台运行 Web 网关并打印一次性管理链接
  integrate --dry-run    预览原生统一目录接入
  restore          离线移除原生接入区块，恢复直连
  start            静默启动或复用 Web 网关，不打开浏览器
  start --api      前台运行独立 API 服务，需 CODEX_GO_TOKEN
  status           查询本地健康端点
  stop             停止 Web 网关，保留配置。独立 API 模式需管理密钥
  restart          后台重启 Web 网关，未运行时启动，不打开浏览器
  autostart status|enable|disable  查询、开启或关闭当前用户登录时自动启动网关
  stats | reload   查询统计或重载独立 API 服务，需独立管理密钥
  version          显示版本
使用 CODEX_GO_HOME 指定配置目录，默认 ~/.codex-go。
后台 Web 网关显示系统托盘图标。启动前设置 CODEX_GO_NO_TRAY=1 可关闭。`

type output struct{ json bool }

func (o output) print(msg string, data any) {
	if o.json {
		_ = json.NewEncoder(os.Stdout).Encode(data)
	} else {
		fmt.Println(msg)
	}
}

func main() {
	args := os.Args[1:]
	// Keep paths separate, including spaces. Login never creates a missing
	// config or prints a management ticket.
	if len(args) > 0 && args[0] == startup.LoginFlag {
		detach()
		if len(args) != 3 || !filepath.IsAbs(args[1]) || !filepath.IsAbs(args[2]) {
			os.Exit(1)
		}
		if err := serveWeb(args[1], integration.Home(args[2]), output{}, true); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		return
	}
	if len(args) == 0 {
		detach()
	}
	out := output{json: slices.Contains(args, "--json")}
	args = slices.DeleteFunc(args, func(arg string) bool { return arg == "--json" })
	if err := run(strings.Join(args, " "), out); err != nil {
		if out.json {
			out.print("", map[string]string{"error": err.Error()})
		} else {
			fmt.Fprintln(os.Stderr, err)
		}
		os.Exit(1)
	}
}

func home() (string, error) {
	if dir := os.Getenv("CODEX_GO_HOME"); dir != "" {
		return filepath.Abs(dir)
	}
	dir, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, ".codex-go"), nil
}

func run(cmd string, out output) error {
	switch cmd {
	case "help", "-h", "--help":
		out.print(usage, map[string]string{"usage": usage})
		return nil
	case "version", "--version":
		out.print("codex-go "+version, map[string]string{"version": version})
		return nil
	case "restore":
		h, err := integration.NativeHome()
		if err != nil {
			return err
		}
		if err = h.Restore(); err != nil {
			return err
		}
		out.print("已移除网关接入区块，请重启原生客户端", map[string]bool{"restored": true})
		return nil
	}
	dir, err := home()
	if err != nil {
		return err
	}
	path := filepath.Join(dir, "config.toml")
	switch cmd {
	case "autostart status", "autostart enable", "autostart disable":
		native, err := integration.NativeHome()
		if err != nil {
			return err
		}
		setting := startup.New(dir, string(native))
		if cmd == "autostart enable" {
			if _, err := config.Load(path); err != nil {
				return err
			}
		}
		if cmd != "autostart status" {
			if err := setting.Set(cmd == "autostart enable"); err != nil {
				return err
			}
		}
		enabled, err := setting.Enabled()
		if err != nil {
			return err
		}
		message := "跟随系统启动已关闭"
		if enabled {
			message = "跟随系统启动已开启"
		}
		out.print(message, map[string]bool{"enabled": enabled})
		return nil
	case "init":
		if err := createConfig(path); err != nil {
			return err
		}
		out.print("已创建 "+path, map[string]string{"config": path})
		return nil
	case "start --api":
		return serve(path, out)
	case "", "web", "web --no-open", "web --foreground", "web --foreground --tray", "start", "restart":
		if _, err := os.Stat(path); os.IsNotExist(err) {
			if err := createConfig(path); err != nil && !os.IsExist(err) {
				return err
			}
		}
		if cmd == "web --foreground" || cmd == "web --foreground --tray" {
			native, err := integration.NativeHome()
			if err != nil {
				return err
			}
			return serveWeb(dir, native, out, cmd == "web --foreground --tray")
		}
	}
	c, err := config.Load(path)
	if err != nil {
		return err
	}
	switch cmd {
	case "integrate --dry-run":
		h, err := integration.NativeHome()
		if err != nil {
			return err
		}
		catalogConfig, err := subscription.Preview(path, c)
		if err != nil {
			return err
		}
		p, err := h.Inspect(catalogConfig)
		if err != nil {
			return err
		}
		out.print(fmt.Sprintf("目标 %s\n官方目录 %d 项，关联订阅 %d 项，第三方 %d 项\n%s", p.Config, len(p.Official), len(catalogConfig.Routes)-len(c.Routes), len(c.Routes), p.Preview), p)
	case "doctor":
		if _, err := c.Secrets(); err != nil {
			return err
		}
		warnings := []string{}
		if len(c.Routes) == 0 {
			warnings = append(warnings, "尚无启用的模型")
		}
		for id, p := range c.Providers {
			if p.Enabled && strings.HasPrefix(p.BaseURL, "http:") {
				warnings = append(warnings, id+" 使用明文 HTTP，密钥与会话可能泄露")
			}
		}
		out.print(fmt.Sprintf("配置有效，%d 条路由。%s", len(c.Routes), strings.Join(warnings, "。")), map[string]any{"routes": len(c.Routes), "warnings": warnings, "valid": true})
	case "", "web", "web --no-open", "start", "stop", "restart":
		return manageWeb(dir, c.Server.Addr(), cmd, out)
	case "status", "reload", "stats":
		return control(c.Server.Addr(), cmd, out)
	case "provider list":
		ids := make([]string, 0, len(c.Providers))
		for id := range c.Providers {
			ids = append(ids, id)
		}
		slices.Sort(ids)
		data := make([]map[string]any, 0, len(ids))
		var lines []string
		for _, id := range ids {
			p := c.Providers[id]
			data = append(data, map[string]any{"id": id, "name": p.Name, "enabled": p.Enabled})
			lines = append(lines, fmt.Sprintf("%s\t%s\tenabled=%t", id, p.Name, p.Enabled))
		}
		out.print(strings.Join(lines, "\n"), data)
	case "models list":
		data := make([]map[string]string, 0, len(c.Routes))
		var lines []string
		for _, r := range c.Sorted() {
			data = append(data, map[string]string{"slug": r.Slug, "display_name": r.Model.DisplayName, "upstream": r.Model.ID})
			lines = append(lines, fmt.Sprintf("%s\t%s\t→ %s", r.Slug, r.Model.DisplayName, r.Model.ID))
		}
		out.print(strings.Join(lines, "\n"), data)
	case "models refresh":
		file := filepath.Join(dir, "codex-go-catalog.json")
		changed, err := catalog.Refresh(file, c)
		if err != nil {
			return err
		}
		out.print(fmt.Sprintf("模型目录 %s，内容变更 %t", file, changed), map[string]any{"catalog": file, "changed": changed})
	default:
		return errors.New("未知命令，运行 codex-go help 查看用法")
	}
	return nil
}

func createConfig(path string) error {
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return err
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	if _, err := f.Write(configs.Example); err != nil {
		f.Close()
		return err
	}
	return f.Close()
}

func serve(path string, out output) error {
	g, err := proxy.New(path)
	if err != nil {
		return err
	}
	defer g.Close()
	ln, err := net.Listen("tcp4", g.Addr())
	if err != nil {
		return err
	}
	srv := &http.Server{Handler: g, ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 2 * time.Minute, IdleTimeout: 90 * time.Second, MaxHeaderBytes: 32 << 10, ErrorLog: log.New(io.Discard, "", 0)}
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- srv.Serve(ln) }()
	out.print("正在运行 http://"+g.Addr()+"，按 Ctrl+C 停止。启用的供应商将收到请求内容，HTTP 上游使用明文。", map[string]string{"status": "running", "address": g.Addr()})
	select {
	case err := <-done:
		return err
	case <-ctx.Done():
	case <-g.Done():
	}
	shutdown, stop := context.WithTimeout(context.Background(), 10*time.Second)
	defer stop()
	if err := srv.Shutdown(shutdown); err != nil {
		return srv.Close()
	}
	return nil
}

func checkHealth(addr string) error {
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+addr+"/health", nil)
	if err != nil {
		return err
	}
	tr := http.Transport{DisableKeepAlives: true}
	res, err := tr.RoundTrip(req)
	if err != nil {
		return errors.New("无法连接本地网关")
	}
	defer res.Body.Close()
	var status struct{ Service, Status string }
	if res.StatusCode != 200 || json.NewDecoder(io.LimitReader(res.Body, 1024)).Decode(&status) != nil || status.Service != "codex-go" || status.Status != "ok" {
		return errors.New("服务健康检查失败")
	}
	return nil
}

func control(addr, cmd string, out output) error {
	if cmd == "status" {
		if err := checkHealth(addr); err != nil {
			return err
		}
		out.print("网关运行正常，地址 "+addr, map[string]any{"command": cmd, "ok": true, "address": addr})
		return nil
	}
	token := os.Getenv(config.AdminEnv)
	if !config.ValidToken(token) {
		return errors.New("需设置独立的 CODEX_GO_ADMIN_TOKEN")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://"+addr+"/_control/"+cmd, nil)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	tr := &http.Transport{DisableKeepAlives: true}
	res, err := tr.RoundTrip(req)
	if err != nil {
		return errors.New("无法连接本地网关")
	}
	defer res.Body.Close()
	if cmd == "stats" && res.StatusCode == 200 {
		var data proxy.Statistics
		if json.NewDecoder(io.LimitReader(res.Body, 1<<20)).Decode(&data) != nil {
			return errors.New("统计响应错误")
		}
		msg := "近 72 小时 · 统计起点 " + data.Since.Format(time.RFC3339)
		if data.StorageError {
			msg += "\n本机用量文件读写异常，统计可能不完整"
		}
		msg += "\n官方订阅  " + formatUsage(data.Subscription)
		ids := slices.Sorted(maps.Keys(data.Providers))
		for _, id := range ids {
			if strings.HasPrefix(id, config.PlanPrefix) {
				msg += "\n关联订阅 " + id + "  " + formatUsage(data.Providers[id])
			}
		}
		msg += "\n第三方合计  " + formatUsage(data.ThirdParty)
		for _, id := range ids {
			if strings.HasPrefix(id, config.PlanPrefix) {
				continue
			}
			v := data.Providers[id]
			msg += fmt.Sprintf("\n  %s  %s  最近 %dms", id, formatUsage(v), v.LastMS)
		}
		out.print(msg, data)
		return nil
	} else if res.StatusCode != 204 {
		return fmt.Errorf("管理操作失败，HTTP %d", res.StatusCode)
	}
	out.print(cmd+" 成功", map[string]any{"command": cmd, "ok": true, "address": addr})
	return nil
}

func formatUsage(v proxy.Counts) string {
	tokens, rate := "未报告", "未报告"
	if v.Reported > 0 {
		tokens = fmt.Sprintf("%d（输入 %d / 输出 %d，%d 次有用量）", v.Input+v.Output, v.Input, v.Output, v.Reported)
	}
	if v.CacheInput > 0 {
		rate = fmt.Sprintf("%.1f%%（%d / %d）", 100*float64(v.Cached)/float64(v.CacheInput), v.Cached, v.CacheInput)
	}
	return fmt.Sprintf("请求 %d  处理中 %d  错误 %d  Token %s  缓存命中率 %s", v.Requests, v.Inflight, v.Errors, tokens, rate)
}
