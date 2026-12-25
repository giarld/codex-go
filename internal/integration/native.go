// Package integration owns exactly two root settings in the native config.
// Never read auth.json. Never copy the cache envelope or change provider id.
package integration

import (
	"bytes"
	"cmp"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"codex-go/internal/catalog"
	"codex-go/internal/config"
	"github.com/pelletier/go-toml/v2"
)

const (
	begin       = "# >>> codex-go managed v1"
	end         = "# <<< codex-go managed v1"
	catalogName = "codex-go-catalog.json"
)

type Home string

func NativeHome() (Home, error) {
	dir := os.Getenv("CODEX_HOME")
	if dir == "" {
		u, err := os.UserHomeDir()
		if err != nil {
			return "", err
		}
		dir = filepath.Join(u, ".codex")
	}
	dir, err := filepath.Abs(dir)
	return Home(dir), err
}
func (h Home) path(name string) string { return filepath.Join(string(h), name) }
func (h Home) Catalog() string         { return h.path(catalogName) }

type Mode struct {
	Slug        string `json:"slug"`
	DisplayName string `json:"display_name"`
	Visibility  string `json:"visibility"`
	Priority    int64  `json:"priority"`
	Window      int64  `json:"context_window,omitempty"`
	MaxWindow   int64  `json:"max_context_window,omitempty"`
	Default     string `json:"default_reasoning_level,omitempty"`
	Efforts     []struct {
		Effort string `json:"effort"`
	} `json:"supported_reasoning_levels"`
	Tiers []struct {
		ID string `json:"id"`
	} `json:"service_tiers"`
	Additional []string `json:"additional_speed_tiers"`
}

func (m Mode) preset() catalog.Preset {
	result := catalog.Preset{Window: m.Window}
	if result.Window <= 0 {
		result.Window = m.MaxWindow
	}
	for _, level := range m.Efforts {
		if config.ValidEffort(level.Effort) && !slices.Contains(result.Efforts, level.Effort) {
			result.Efforts = append(result.Efforts, level.Effort)
		}
	}
	if slices.Contains(result.Efforts, m.Default) {
		result.Default = m.Default
	} else if len(result.Efforts) != 0 {
		result.Default = result.Efforts[0]
	}
	return result
}

type Plan struct {
	Active   bool                      `json:"active"`
	Pending  bool                      `json:"pending"`
	Official []Mode                    `json:"official"`
	Presets  map[string]catalog.Preset `json:"presets,omitempty"`
	Config   string                    `json:"config"`
	Catalog  string                    `json:"catalog"`
	Preview  string                    `json:"preview"`
	Revision string                    `json:"revision"`
	Prefix   string                    `json:"-"`
	merged   []byte
	original []byte
	previous []byte
}

// LinkedModels returns only aliases already published by a confirmed
// integration. A fresh login must not silently enable new paid routes.
func (p Plan) LinkedModels() map[string]bool {
	data := p.merged
	if p.Pending {
		data = p.previous
	}
	out := make(map[string]bool)
	if !bytes.Contains(data, []byte(config.PlanPrefix)) {
		return out
	}
	var doc struct {
		Models []struct {
			Slug string `json:"slug"`
		} `json:"models"`
	}
	if json.Unmarshal(data, &doc) == nil {
		for _, m := range doc.Models {
			if strings.HasPrefix(m.Slug, config.PlanPrefix) {
				out[m.Slug] = true
			}
		}
	}
	return out
}

type rawCatalog struct {
	Models []json.RawMessage `json:"models"`
}

// CatalogOrder keeps user-hidden rows editable. Models added after a manual
// sort follow the saved rows, in their original priority order.
func (p Plan) CatalogOrder(c *config.Config) (defaults, ordered []string) {
	priority := make(map[string]int64)
	for _, m := range p.Official {
		if m.Visibility == "list" {
			defaults = append(defaults, m.Slug)
			priority[m.Slug] = m.Priority
		}
	}
	for _, r := range c.Sorted() {
		defaults = append(defaults, r.Slug)
		priority[r.Slug] = int64(r.Model.Priority)
	}
	slices.SortStableFunc(defaults, func(a, b string) int {
		return cmp.Compare(priority[a], priority[b])
	})
	for _, slug := range c.ModelOrder {
		if _, ok := priority[slug]; ok {
			ordered = append(ordered, slug)
			delete(priority, slug)
		}
	}
	for _, slug := range defaults {
		if _, ok := priority[slug]; ok {
			ordered = append(ordered, slug)
		}
	}
	return defaults, ordered
}

// Publish both the requested array order and the priority used by Codex.
// Leave native-only entries and unmodified cache records intact.
func (raw *rawCatalog) customize(p Plan, c *config.Config) error {
	if len(c.ModelOrder) == 0 && len(c.HiddenModels) == 0 {
		return nil
	}
	var rank map[string]int
	out := make([]json.RawMessage, 0, len(raw.Models))
	if len(c.ModelOrder) > 0 {
		_, order := p.CatalogOrder(c)
		rank = make(map[string]int, len(order))
		for i, slug := range order {
			rank[slug] = i
		}
		out = out[:len(order)]
	}
	for i, entry := range raw.Models {
		hide := false
		if i < len(p.Official) {
			m := p.Official[i]
			if m.Visibility != "list" {
				out = append(out, entry)
				continue
			}
			hide = c.HiddenModels[m.Slug]
		}
		if !hide && rank == nil {
			out = append(out, entry)
			continue
		}
		var fields map[string]json.RawMessage
		if err := json.Unmarshal(entry, &fields); err != nil {
			return err
		}
		if hide {
			fields["visibility"] = json.RawMessage(`"hide"`)
		}
		var position int
		if rank != nil {
			var slug string
			if err := json.Unmarshal(fields["slug"], &slug); err != nil {
				return err
			}
			var ok bool
			position, ok = rank[slug]
			if !ok || out[position] != nil {
				return errors.New("模型目录与排序不一致，已停止合并")
			}
			fields["priority"] = json.RawMessage(strconv.Itoa(position))
		}
		b, err := json.Marshal(fields)
		if err != nil {
			return err
		}
		if rank != nil {
			out[position] = b
		} else {
			out = append(out, b)
		}
	}
	raw.Models = out
	return nil
}

var validSlug = regexp.MustCompile("^[a-zA-Z0-9][a-zA-Z0-9_.:-]*$")
var validPrefix = regexp.MustCompile("^/native/[A-Z2-7]{52,128}/v1$")

func (h Home) read() ([]byte, map[string]any, error) {
	b, err := os.ReadFile(h.path("config.toml"))
	if err != nil {
		return nil, nil, errors.New("未找到可读的原生 config.toml")
	}
	var root map[string]any
	if len(b) > 4<<20 || toml.Unmarshal(b, &root) != nil {
		return nil, nil, errors.New("原生 TOML 格式不正确或过大，未修改")
	}
	return b, root, nil
}

func (h Home) block(addr, prefix string) string {
	return fmt.Sprintf("%s\nopenai_base_url = \"http://%s%s\"\nmodel_catalog_json = '%s'\n%s\n", begin, addr, prefix, h.Catalog(), end)
}

func (h Home) owned(b []byte, root map[string]any) (string, string, error) {
	if !bytes.Contains(b, []byte(begin)) && !bytes.Contains(b, []byte(end)) {
		return "", "", nil
	}
	base, _ := root["openai_base_url"].(string)
	u, err := url.Parse(base)
	if err == nil && u.Scheme == "http" && u.Hostname() == "127.0.0.1" && validPrefix.MatchString(u.Path) {
		block := h.block(u.Host, u.Path)
		if !bytes.Contains(b, []byte(block)) {
			block = strings.ReplaceAll(block, "\n", "\r\n")
		}
		if bytes.Count(b, []byte(block)) == 1 && bytes.Count(b, []byte(begin)) == 1 && bytes.Count(b, []byte(end)) == 1 {
			return block, u.Path, nil
		}
	}
	return "", "", errors.New("接入区块发生冲突，请对照原始备份检查，未覆盖配置")
}

func (h Home) Inspect(c *config.Config) (Plan, error) {
	p := Plan{Config: h.path("config.toml"), Catalog: h.Catalog(), Preview: h.block(c.Server.Addr(), "/native/<本机随机路径>/v1")}
	b, root, err := h.read()
	if err != nil {
		return p, err
	}
	p.original = b
	p.Revision = config.Revision(b)
	if strings.ContainsAny(p.Catalog, "'\r\n") {
		return p, errors.New("目录路径含不支持的字符")
	}
	block, prefix, err := h.owned(b, root)
	if err != nil {
		return p, err
	}
	p.Active = block != ""
	p.Prefix = prefix
	if p.Active && strings.ReplaceAll(block, "\r\n", "\n") != h.block(c.Server.Addr(), prefix) {
		return p, errors.New("网关端口已更改，请先恢复原生配置")
	}
	if !p.Active && (root["openai_base_url"] != nil || root["model_catalog_json"] != nil) {
		return p, errors.New("原生配置已指定请求地址或模型目录，禁止覆盖")
	}
	if v := root["model_provider"]; v != nil && v != "openai" {
		return p, errors.New("需要先将原生供应商设为 openai")
	}
	cache, err := os.ReadFile(h.path("models_cache.json"))
	if err != nil {
		return p, errors.New("未找到官方模型缓存，请先打开原生客户端刷新模型")
	}
	var raw rawCatalog
	if len(cache) > 32<<20 || json.Unmarshal(cache, &raw) != nil || len(raw.Models) == 0 {
		return p, errors.New("官方模型缓存无效，未写入")
	}
	seen := make(map[string]bool)
	p.Presets = make(map[string]catalog.Preset)
	for _, entry := range raw.Models {
		var m Mode
		if json.Unmarshal(entry, &m) != nil || !validSlug.MatchString(m.Slug) || seen[m.Slug] {
			return p, errors.New("模型缓存含重复或非官方形式的模型 ID，已停止合并")
		}
		seen[m.Slug] = true
		p.Official = append(p.Official, m)
		if preset := m.preset(); len(preset.Efforts) > 0 || preset.Window > 0 {
			p.Presets[m.Slug] = preset
		}
	}
	third, err := catalog.RenderWithPresets(c, p.Presets)
	if err != nil {
		return p, err
	}
	var list rawCatalog
	if err = json.Unmarshal(third, &list); err != nil {
		return p, err
	}
	raw.Models = append(raw.Models, list.Models...)
	if err = raw.customize(p, c); err != nil {
		return p, err
	}
	p.merged, err = json.Marshal(raw)
	if err != nil {
		return p, err
	}
	if p.Active {
		p.previous, err = os.ReadFile(p.Catalog)
		if err != nil && !os.IsNotExist(err) {
			return p, errors.New("无法读取已接入的模型目录，请检查文件权限")
		}
		p.Pending = !bytes.Equal(p.previous, p.merged)
	}
	p.Revision = planRevision(p.original, p.previous, p.merged)
	return p, nil
}

func planRevision(configFile, previous, merged []byte) string {
	return config.Revision([]byte(config.Revision(configFile) + config.Revision(previous) + config.Revision(merged)))
}

func (h Home) backup(expected []byte, name string) error {
	current, err := os.ReadFile(h.path("config.toml"))
	if err != nil || !bytes.Equal(current, expected) {
		return errors.New("原生配置已经变化，请重新预览")
	}
	return config.WriteAtomic(h.path(name), current)
}

func (h Home) Apply(c *config.Config, revision string) (Plan, error) {
	p, err := h.Inspect(c)
	if err != nil {
		return p, err
	}
	if revision == "" || revision != p.Revision {
		return p, errors.New("原生配置已经变化，请重新预览")
	}
	if !p.Active {
		if _, err := os.Lstat(p.Catalog); !os.IsNotExist(err) {
			return p, errors.New("目标模型目录文件已经存在，请先将它移至其他位置")
		}
		if err = h.backup(p.original, "config.toml.codex-go.bak"); err != nil {
			return p, err
		}
		p.Prefix = "/native/" + rand.Text() + rand.Text() + "/v1"
	} else {
		if !p.Pending {
			return p, nil
		}
		if p.previous != nil {
			if err = config.WriteAtomic(p.Catalog+".bak", p.previous); err != nil {
				return p, err
			}
		}
	}
	if err = config.WriteAtomic(p.Catalog, p.merged); err != nil {
		return p, err
	}
	if !p.Active {
		data := append([]byte(h.block(c.Server.Addr(), p.Prefix)), p.original...)
		// Recheck the exact bytes immediately before publishing the patch.
		current, e := os.ReadFile(p.Config)
		if e != nil || !bytes.Equal(current, p.original) {
			err = errors.New("原生配置已经变化，请重新预览")
		} else {
			err = config.WriteAtomic(p.Config, data)
		}
		if err != nil {
			_ = os.Remove(p.Catalog)
			return p, err
		}
		p.original = data
		p.Active = true
	}
	p.Pending = false
	p.Revision = planRevision(p.original, p.merged, p.merged)
	return p, nil
}

// Restore works offline, even when the gateway TOML or model cache is lost.
func (h Home) Restore() error {
	b, root, err := h.read()
	if err != nil {
		return err
	}
	block, _, err := h.owned(b, root)
	if err != nil {
		return err
	}
	if block == "" {
		return nil
	}
	restored := bytes.Replace(b, []byte(block), nil, 1)
	var check map[string]any
	if toml.Unmarshal(restored, &check) != nil {
		return errors.New("还原后配置无效，已停止")
	}
	if err = h.backup(b, "config.toml.codex-go.before-restore.bak"); err != nil {
		return err
	}
	if err = config.WriteAtomic(h.path("config.toml"), restored); err != nil {
		return err
	}
	// Keep the generated file for manual recovery instead of deleting user edits.
	if _, err = os.Lstat(h.Catalog()); err == nil {
		return os.Rename(h.Catalog(), h.Catalog()+".previous")
	}
	return nil
}
