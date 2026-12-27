// Package config builds immutable routing snapshots from local TOML.
package config

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"net"
	"net/netip"
	"net/url"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/pelletier/go-toml/v2"
)

const (
	// PlanPrefix is outside the configurable provider namespace.
	PlanPrefix = "chatgpt/"
	TokenEnv   = "CODEX_GO_TOKEN"
	AdminEnv   = "CODEX_GO_ADMIN_TOKEN"
)

type Server struct {
	Host string `toml:"host"`
	Port int    `toml:"port"`
}

func (s Server) Addr() string { return net.JoinHostPort(s.Host, strconv.Itoa(s.Port)) }

type Provider struct {
	Name          string  `toml:"name"`
	Enabled       bool    `toml:"enabled"`
	Type          string  `toml:"type"`
	BaseURL       string  `toml:"base_url"`
	KeyEnv        string  `toml:"api_key_env"`
	Protected     string  `toml:"protected_key,omitempty" json:"-"`
	AllowPrivate  bool    `toml:"allow_private"`
	AllowHTTP     bool    `toml:"allow_http"`
	AllowLoopback bool    `toml:"allow_loopback"`
	Models        []Model `toml:"models"`
}
type Model struct {
	ID          string   `toml:"id"`
	Alias       string   `toml:"alias"`
	DisplayName string   `toml:"display_name"`
	Enabled     bool     `toml:"enabled"`
	Window      int64    `toml:"context_window"`
	Efforts     []string `toml:"reasoning_efforts"`
	Default     string   `toml:"default_effort"`
	Image       bool     `toml:"image_input"`
	Audio       bool     `toml:"audio_input,omitempty"`
	Summary     bool     `toml:"reasoning_summary"`
	Priority    int32    `toml:"priority"`

	// Only the linked account's Codex profile supplies these capabilities.
	SearchTool             bool  `toml:"-" json:",omitempty"`
	Fast                   bool  `toml:"-" json:",omitempty"`
	MaxWindow              int64 `toml:"-" json:",omitempty"`
	EffectiveWindowPercent int64 `toml:"-" json:",omitempty"`
	ExperimentalContext    bool  `toml:"-" json:",omitempty"`
	AutoCompactTokenLimit  int64 `toml:"-" json:",omitempty"`
}
type File struct {
	// Use the Codex slug, including the provider prefix for third-party aliases.
	HiddenModels map[string]bool     `toml:"hidden_models,omitempty"`
	ModelOrder   []string            `toml:"model_order,omitempty"`
	Server       Server              `toml:"server"`
	Providers    map[string]Provider `toml:"providers"`
}

type Route struct {
	Slug       string
	ProviderID string
	Model      Model
}

type Config struct {
	File
	Routes   map[string]Route
	Revision string
}

var (
	providerID = regexp.MustCompile("^[a-z][a-z0-9_-]{0,62}$")
	modelID    = regexp.MustCompile("^[a-zA-Z0-9][a-zA-Z0-9_.:/-]{0,254}$")
	envName    = regexp.MustCompile("^[a-zA-Z_][a-zA-Z0-9_]{0,126}$")
	hostname   = regexp.MustCompile("^[a-zA-Z0-9.-]+$")
)

func Load(path string) (*Config, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, 1<<20+1))
	if err != nil {
		return nil, err
	}
	return Parse(b)
}

func Parse(b []byte) (*Config, error) {
	if len(b) > 1<<20 {
		return nil, errors.New("配置文件超过 1 MiB")
	}
	var file File
	if err := toml.NewDecoder(bytes.NewReader(b)).DisallowUnknownFields().Decode(&file); err != nil {
		// A decoder diagnostic may include a literal secret pasted into the file.
		var de *toml.DecodeError
		if errors.As(err, &de) {
			line, col := de.Position()
			return nil, fmt.Errorf("TOML 无效（行 %d，列 %d）", line, col)
		}
		return nil, errors.New("TOML 格式或字段错误，请核对示例配置")
	}
	if file.Server.Host != "127.0.0.1" || file.Server.Port < 1 || file.Server.Port > 65535 {
		return nil, errors.New("必须使用 127.0.0.1 和有效端口")
	}
	c := &Config{File: file, Routes: make(map[string]Route), Revision: Revision(b)}
	for id, p := range file.Providers {
		if !providerID.MatchString(id) || id == "openai" || id == "chatgpt" {
			return nil, errors.New("供应商 ID 不合法或为官方保留名")
		}
		if !p.Enabled {
			// Retire untouched starter rows in memory. The revision still
			// describes the original file, which is backed up on the next save.
			if isLegacyExample(id, p) {
				delete(file.Providers, id)
			}
			continue
		}
		if p.Name == "" || p.Type != "openai-responses" || (p.Protected == "" && !validKeyName(p.KeyEnv)) || (p.Protected != "" && p.KeyEnv != "") {
			return nil, fmt.Errorf("%s 的名称、类型或密钥环境变量名无效", id)
		}
		if err := validateURL(p); err != nil {
			return nil, fmt.Errorf("%s: %w", id, err)
		}
		for _, m := range p.Models {
			if !m.Enabled {
				continue
			}
			if m.Alias == "" {
				m.Alias = m.ID
			}
			if !modelID.MatchString(m.ID) || !modelID.MatchString(m.Alias) || strings.Contains(m.Alias, "/") || m.Window < 0 || m.Priority < 0 {
				return nil, fmt.Errorf("%s 的模型 ID、别名、上下文或优先级无效，含斜杠的上游 ID 需要单段别名", id)
			}
			for i, e := range m.Efforts {
				if !ValidEffort(e) || slices.Contains(m.Efforts[:i], e) {
					return nil, fmt.Errorf("%s 的推理级别无效或重复", id)
				}
			}
			if m.Default == "" && len(m.Efforts) > 0 {
				m.Default = m.Efforts[0]
			}
			if m.Default != "" && !slices.Contains(m.Efforts, m.Default) {
				return nil, fmt.Errorf("%s 默认推理级别不在可选列表中", id)
			}
			if m.DisplayName == "" {
				m.DisplayName = p.Name + " / " + m.Alias
			}
			slug := id + "/" + m.Alias
			if _, exists := c.Routes[slug]; exists {
				return nil, fmt.Errorf("重复模型 %s", slug)
			}
			c.Routes[slug] = Route{slug, id, m}
		}
	}
	return c, nil
}

func ValidEffort(e string) bool {
	return slices.Contains([]string{"none", "minimal", "low", "medium", "high", "xhigh", "max", "ultra", "persistent"}, e)
}

func validKeyName(name string) bool {
	upper := strings.ToUpper(name)
	return envName.MatchString(name) && !strings.HasPrefix(upper, "OPENAI_") && !strings.HasPrefix(upper, "CHATGPT_") && !strings.HasPrefix(upper, "CODEX_")
}

func validateURL(p Provider) error {
	u, err := url.Parse(p.BaseURL)
	bad := errors.New("上游地址无效，需 HTTPS，私网或本机访问及明文 HTTP 需分别授权")
	if err != nil || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || strings.ContainsAny(p.BaseURL, "#%\\") || strings.Contains(u.Path, "..") || strings.HasSuffix(u.Host, ":") {
		return bad
	}
	if port := u.Port(); port != "" {
		n, err := strconv.Atoi(port)
		if err != nil || n < 1 || n > 65535 {
			return bad
		}
	}
	plain := u.Scheme == "http"
	// Official endpoints have their own fixed transports. Never
	// register a built-in API or ChatGPT host as a third-party route.
	host := strings.TrimRight(strings.ToLower(u.Hostname()), ".")
	for _, domain := range []string{"chatgpt.com", "openai.com"} {
		if host == domain || strings.HasSuffix(host, "."+domain) {
			return errors.New("官方地址请使用 Codex 原生直连")
		}
	}
	if u.Scheme != "https" && !(plain && p.AllowHTTP && (p.AllowPrivate || p.AllowLoopback)) {
		return bad
	}
	if addr, err := netip.ParseAddr(u.Hostname()); err == nil {
		if !p.Allowed(addr, plain) {
			return bad
		}
	} else if !hostname.MatchString(u.Hostname()) {
		return bad
	}
	return nil
}

func (c *Config) Sorted() []Route {
	routes := make([]Route, 0, len(c.Routes))
	for _, r := range c.Routes {
		routes = append(routes, r)
	}
	slices.SortFunc(routes, func(a, b Route) int {
		if a.Model.Priority != b.Model.Priority {
			return int(a.Model.Priority) - int(b.Model.Priority)
		}
		return strings.Compare(a.Slug, b.Slug)
	})
	return routes
}

type Secrets struct {
	Token, Admin string
	Keys         map[string]string
}

func ValidToken(v string) bool { return len(v) >= 32 && validSecret(v) }
func validSecret(v string) bool {
	return len(v) > 0 && len(v) <= 8192 && strings.IndexFunc(v, func(r rune) bool { return r < 33 || r > 126 }) < 0
}

func (c *Config) Secrets() (Secrets, error) {
	return c.Resolve(os.Getenv(TokenEnv), os.Getenv(AdminEnv), false)
}
func (c *Config) Resolve(token, admin string, allowMissing bool) (Secrets, error) {
	s := Secrets{Token: token, Admin: admin, Keys: make(map[string]string)}
	if !ValidToken(s.Token) || s.Admin != "" && (!ValidToken(s.Admin) || s.Admin == s.Token) {
		return Secrets{}, errors.New("CODEX_GO_TOKEN 必填，CODEX_GO_ADMIN_TOKEN 可选且须不同，均需至少 32 个非空白 ASCII 字符")
	}
	for id, p := range c.Providers {
		if !p.Enabled {
			continue
		}
		key, err := p.Key(id)
		if err != nil || key == s.Token || key == s.Admin {
			if allowMissing {
				continue
			}
			if p.Protected != "" {
				return Secrets{}, fmt.Errorf("%s 的加密凭据不可用，请在当前系统用户下重新输入密钥", id)
			}
			return Secrets{}, fmt.Errorf("%s 需要独立有效的环境变量 %s", id, p.KeyEnv)
		}
		s.Keys[id] = key
	}
	return s, nil
}
