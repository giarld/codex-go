// Package admin serves the embedded desktop management application.
package admin

import (
	"bytes"
	"context"
	"embed"
	"encoding/json"
	"errors"
	"io"
	"maps"
	"net/http"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"codex-go/internal/catalog"
	"codex-go/internal/config"
	"codex-go/internal/integration"
	"codex-go/internal/proxy"
	"codex-go/internal/quota"
	"codex-go/internal/subscription"
)

//go:embed web/*
var assets embed.FS

type Startup interface {
	Enabled() (bool, error)
	Set(bool) error
}

type Server struct {
	Language    *Language
	startup     Startup
	g           *proxy.Gateway
	native      *proxy.Native
	accounts    *subscription.Manager
	quota       *quota.Service
	primaryMu   sync.Mutex
	readPrimary func(context.Context, string) (quota.Primary, error)
	home        integration.Home
	auth        sessions
	version     string
	updates     updateChecker
	started     time.Time
	mu          sync.Mutex
}

func New(g *proxy.Gateway, home integration.Home, root, version string, startup Startup) *Server {
	s := &Server{
		Language: newLanguage(filepath.Dir(g.ConfigPath())),
		startup:  startup,
		g:        g, native: proxy.NewNative(g), home: home, version: version, started: time.Now(),
		auth: sessions{root: root, used: map[string]time.Time{}, live: map[string]time.Time{}},
	}
	s.accounts = subscription.Open(g.ConfigPath(), g.Config().Server)
	s.quota = quota.New(g.ConfigPath(), s.accounts)
	s.readPrimary = quota.ReadPrimary
	s.native.Codex = s.quota
	views, _ := s.accounts.Views()
	if p, err := home.Inspect(subscription.Catalog(g.Config(), views)); err == nil && p.Active {
		s.native.Set(p)
	}
	return s
}
func (s *Server) Close() { s.quota.Close(); s.native.Close(); s.accounts.Close() }
func reply(w http.ResponseWriter, code int, data any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(data)
}
func reject(w http.ResponseWriter, code int, msg string) {
	reply(w, code, map[string]string{"error": msg})
}

type command struct {
	Language        string
	Ticket          string
	Name            string
	Hours           int
	Revision        string
	Challenge       string
	GatewayRevision string
	ID              string
	Visible         *bool
	Enabled         *bool
	Order           []string
	Provider        config.Provider

	Key       string
	UseStored bool
	Confirm   bool
}

func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	path := r.URL.Path
	if !strings.HasPrefix(path, "/admin") {
		s.native.ServeHTTP(w, r)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Security-Policy", "default-src 'none'; script-src 'self'; style-src 'self'; img-src 'self' data:; connect-src 'self'; base-uri 'none'; frame-ancestors 'none'; form-action 'none'")
	w.Header().Set("X-Frame-Options", "DENY")
	w.Header().Set("Referrer-Policy", "no-referrer")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	if r.Host != s.g.Addr() || r.URL.IsAbs() || r.URL.RawPath != "" || r.URL.RawQuery != "" || r.Header.Get("Upgrade") != "" {
		reject(w, 403, "地址无效")
		return
	}
	if r.Method == "GET" {
		var file, kind string
		switch path {
		case "/admin", "/admin/", "/admin/stats":
			file = "index.html"
			kind = "text/html"
		case "/admin/app.css", "/admin/usage.css":
			file = strings.TrimPrefix(path, "/admin/")
			kind = "text/css"
		case "/admin/app.js", "/admin/usage.js", "/admin/accounts.js", "/admin/i18n.js", "/admin/errors.js":
			file = strings.TrimPrefix(path, "/admin/")
			kind = "text/javascript"
		case "/admin/proof":
			challenge := r.Header.Get("X-Challenge")
			if len(challenge) != 26 {
				reject(w, 400, "无效请求")
				return
			}
			_, _ = io.WriteString(w, Proof(s.auth.root, challenge))
			return
		default:
			http.NotFound(w, r)
			return
		}
		b, err := assets.ReadFile("web/" + file)
		if err != nil {
			http.NotFound(w, r)
			return
		}
		// Localize the first paint and expired-ticket page before login.
		if file == "index.html" && s.Language.Current() == "en" {
			b = bytes.Replace(b, []byte(`lang="zh-CN"`), []byte(`lang="en"`), 1)
		}
		w.Header().Set("Content-Type", kind+"; charset=utf-8")
		_, _ = w.Write(b)
		return
	}
	if r.Method != "POST" || !strings.HasPrefix(path, "/admin/api/") || r.Header.Get("Origin") != "http://"+s.g.Addr() || len(r.Header.Values("Origin")) != 1 ||
		r.Header.Get("Content-Type") != "application/json" || r.Header.Get("X-Codex-Go") != "admin" ||
		(r.Header.Get("Sec-Fetch-Site") != "" && r.Header.Get("Sec-Fetch-Site") != "same-origin") {
		reject(w, 403, "只允许本机管理页面")
		return
	}
	action := strings.TrimPrefix(path, "/admin/api/")
	if action != "login" && !s.auth.valid(r.Header.Get("X-Session")) {
		reject(w, 401, "管理会话已失效")
		return
	}
	var input command
	d := json.NewDecoder(http.MaxBytesReader(w, r.Body, 2<<20))
	d.DisallowUnknownFields()
	if d.Decode(&input) != nil || d.Decode(new(any)) != io.EOF {
		reject(w, 400, "请求内容有误，请检查表单")
		return
	}
	if action == "login" {
		session := s.auth.exchange(input.Ticket)
		if session == "" {
			reject(w, 401, "登录链接已失效")
			return
		}
		reply(w, 200, map[string]string{"session": session})
		return
	}
	if action == "language" {
		if err := s.Language.set(input.Language); err != nil {
			reject(w, 400, err.Error())
			return
		}
		reply(w, 200, map[string]string{"language": input.Language})
		return
	}
	if action == "update" {
		reply(w, 200, s.updates.check(r.Context(), s.version))
		return
	}
	if strings.HasPrefix(action, "account/") {
		s.accountAction(w, r, action, input)
		return
	}
	if action == "usage" {
		report, err := s.g.Usage(input.Hours)
		if err != nil {
			reject(w, 400, err.Error())
			return
		}
		names := make(map[string]string)
		for id, p := range s.g.Config().Providers {
			names[id] = p.Name
		}
		views, _ := s.accounts.Views()
		for _, a := range views {
			names[a.ID] = a.Name
		}
		reply(w, 200, struct {
			proxy.UsageReport
			Names map[string]string `json:"names"`
		}{report, names})
		return
	}
	if action == "test" || action == "discover" {
		p, err := s.provider(input)
		if err != nil {
			reject(w, 400, err.Error())
			return
		}
		ids, err := p.Probe(r.Context(), input.ID, action == "discover", s.g.Config().Server.Port)
		if err != nil {
			reject(w, 400, err.Error())
			return
		}
		reply(w, 200, map[string]any{"models": ids})
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.execute(action, input); err != nil {
		reject(w, 409, err.Error())
		return
	}
	if action == "stop" {
		reply(w, 200, map[string]bool{"stopped": true})
		s.g.Stop()
		return
	}
	s.state(w)
}

func (s *Server) provider(in command) (config.Provider, error) {
	p := in.Provider
	old, exists := s.g.Config().Providers[in.ID]
	if len(in.Key) > 0 {
		if err := p.ProtectKey(in.ID, in.Key); err != nil {
			return p, err
		}
	} else if in.UseStored {
		if !exists || old.BaseURL != p.BaseURL || old.Protected == "" {
			return p, errors.New("地址变更或缺少已保存密钥，请重新输入 API Key")
		}
		p.Protected = old.Protected
		p.KeyEnv = ""
	} else if p.KeyEnv != "" {
		upper := strings.ToUpper(p.KeyEnv)
		if !(strings.HasSuffix(upper, "_KEY") || strings.HasSuffix(upper, "_TOKEN") || exists && old.KeyEnv == p.KeyEnv && old.BaseURL == p.BaseURL) {
			return p, errors.New("新环境变量名请以 _KEY 或 _TOKEN 结尾")
		}
	}
	return p, nil
}

func (s *Server) execute(action string, in command) error {
	views, _ := s.accounts.Views()
	c := subscription.Catalog(s.g.Config(), views)
	switch action {
	case "state":
		return nil
	case "autostart":
		if in.Enabled == nil || !in.Confirm {
			return errors.New("请确认是否跟随系统启动")
		}
		return s.startup.Set(*in.Enabled)
	case "reload":
		return s.g.Reload()
	case "order":
		if in.Order == nil {
			return errors.New("请指定模型顺序")
		}
		if len(in.Order) > 0 {
			// Match the rows returned by state, even before a native cache exists.
			plan, _ := s.home.Inspect(c)
			defaults, _ := plan.CatalogOrder(c)
			slices.Sort(defaults)
			ids := slices.Clone(in.Order)
			slices.Sort(ids)
			if !slices.Equal(ids, defaults) {
				return errors.New("模型列表已变化，请刷新后重新排序")
			}
		}
		f := c.File
		f.ModelOrder = in.Order
		return s.g.Save(f, in.Revision)
	case "visibility":
		if in.Visible == nil {
			return errors.New("请指定模型是否显示")
		}
		if _, ok := c.Routes[in.ID]; !ok {
			plan, err := s.home.Inspect(c)
			if err != nil || !slices.ContainsFunc(plan.Official, func(m integration.Mode) bool {
				return m.Slug == in.ID && m.Visibility == "list"
			}) {
				return errors.New("模型不在当前目录中，请刷新后重试")
			}
		}
		f := c.File
		f.HiddenModels = maps.Clone(c.HiddenModels)
		if *in.Visible {
			delete(f.HiddenModels, in.ID)
		} else {
			if f.HiddenModels == nil {
				f.HiddenModels = make(map[string]bool)
			}
			f.HiddenModels[in.ID] = true
		}
		return s.g.Save(f, in.Revision)
	case "save", "delete":
		f := c.File
		f.Providers = maps.Clone(c.Providers)
		if f.Providers == nil {
			f.Providers = make(map[string]config.Provider)
		}
		if action == "delete" {
			delete(f.Providers, in.ID)
		} else {
			p, err := s.provider(in)
			if err != nil {
				return err
			}
			if p.Enabled && strings.Contains(strings.ToLower(p.BaseURL), ".invalid") {
				return errors.New("请替换示例 API 地址")
			}
			f.Providers[in.ID] = p
		}
		return s.g.Save(f, in.Revision)
	case "integrate":
		if in.GatewayRevision != c.Revision {
			return errors.New("网关配置已更新，请刷新并重新预览")
		}
		if !in.Confirm {
			return errors.New("请先确认接入风险")
		}
		for id, p := range c.Providers {
			if p.Enabled {
				if _, err := p.Key(id); err != nil {
					return errors.New("请先补全已启用供应商的密钥")
				}
			}
		}
		plan, err := s.home.Apply(c, in.Revision)
		if err != nil {
			return err
		}
		s.native.Set(plan)
	case "restore", "stop":
		if !in.Confirm {
			return errors.New("操作未确认")
		}
		if action == "restore" {
			if err := s.home.Restore(); err != nil {
				return err
			}
			s.native.Set(integration.Plan{})
		}
	default:
		return errors.New("不支持该操作")
	}
	return nil
}
func (s *Server) state(w http.ResponseWriter) {
	views, accountIssue := s.accounts.Views()
	c := subscription.Catalog(s.g.Config(), views)
	keys := map[string]string{}
	for id, p := range c.Providers {
		if _, err := p.Key(id); err != nil {
			keys[id] = "missing"
		} else if p.Protected != "" {
			keys[id] = "encrypted"
		} else {
			keys[id] = "env"
		}
	}
	plan, err := s.home.Inspect(c)
	issue := ""
	if err != nil {
		issue = err.Error()
	}
	enabled, startupErr := s.startup.Enabled()
	startupIssue := ""
	if startupErr != nil {
		startupIssue = startupErr.Error()
	}
	stats := s.g.Stats()
	// Include only local observations for the accounts in this snapshot.
	quotas := make(map[string]quotaView, len(views))
	for _, a := range views {
		if q, ok := s.quotaSnapshot(a.ID); ok {
			if q.Codex != nil {
				// Show pending identity only in that account's confirmation dialog.
				q.Codex.Email = ""
				q.Codex.Challenge = ""
			}
			quotas[a.ID] = q
		}
	}
	defaults, order := plan.CatalogOrder(c)
	reply(w, 200, map[string]any{
		"accounts": views, "accountIssue": accountIssue, "planQuotas": quotas,
		"autostart": enabled, "autostartIssue": startupIssue,
		"providers": c.Providers, "hidden": c.HiddenModels, "revision": c.Revision,
		"defaultWindow": catalog.DefaultWindow,
		"order":         order, "defaultOrder": defaults, "customOrder": len(c.ModelOrder) > 0,
		"address": c.Server.Addr(), "keys": keys, "native": plan, "issue": issue,
		"stats": stats.Providers, "since": stats.Since, "started": s.started, "version": s.version,
		"subscription": stats.Subscription, "third_party": stats.ThirdParty, "storage_error": stats.StorageError,
	})
}
