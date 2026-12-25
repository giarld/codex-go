package integration

import (
	"bytes"
	"encoding/json"
	"os"
	"slices"
	"strings"
	"testing"

	"codex-go/internal/catalog"
	"codex-go/internal/config"
)

func TestCatalogContextWindow(t *testing.T) {
	h := Home(t.TempDir())
	if err := os.WriteFile(h.path("config.toml"), []byte("model='native'\n"), 0600); err != nil {
		t.Fatal(err)
	}
	cache := []byte(`{"models":[
		{"slug":"native","context_window":272000,"max_context_window":872000},
		{"slug":"max-only","max_context_window":32000},
		{"slug":"other","context_window":500000,"supported_reasoning_levels":[{"effort":"high"}]}
	]}`)
	if err := os.WriteFile(h.path("models_cache.json"), cache, 0600); err != nil {
		t.Fatal(err)
	}
	c := &config.Config{File: config.File{Server: config.Server{Host: "127.0.0.1", Port: 12345}}, Routes: map[string]config.Route{
		"a/alias":  {Slug: "a/alias", Model: config.Model{ID: "native", Efforts: []string{"low"}, Default: "low"}},
		"b/alias":  {Slug: "b/alias", Model: config.Model{ID: "native", Window: 64000}},
		"a/small":  {Slug: "a/small", Model: config.Model{ID: "max-only"}},
		"a/native": {Slug: "a/native", Model: config.Model{ID: "unknown", Alias: "native"}},
		"a/other":  {Slug: "a/other", Model: config.Model{ID: "other", Window: 96000}},
	}}
	p, err := h.Inspect(c)
	if err != nil {
		t.Fatal(err)
	}
	var parsed struct{ Models []Mode }
	if err := json.Unmarshal(p.merged, &parsed); err != nil {
		t.Fatal(err)
	}
	got := make(map[string]Mode)
	for _, m := range parsed.Models {
		got[m.Slug] = m
	}
	for slug, want := range map[string]int64{"a/alias": 272000, "b/alias": 64000, "a/small": 32000, "a/native": catalog.DefaultWindow, "a/other": 96000} {
		if m := got[slug]; m.Window != want || m.MaxWindow != want {
			t.Errorf("%s window=%d max=%d, want %d", slug, m.Window, m.MaxWindow, want)
		}
	}
	if got["native"].MaxWindow != 872000 || got["a/alias"].Default != "low" || got["a/other"].Default != "high" || c.Routes["a/alias"].Model.Window != 0 {
		t.Error("changed official metadata, reasoning defaults or source configuration")
	}
}

func TestCatalogOrder(t *testing.T) {
	h := Home(t.TempDir())
	cache := []byte(`{"models":[{"slug":"native","visibility":"list","priority":4,"extra":9007199254740993},{"slug":"private","visibility":"hide","priority":9},{"slug":"new","visibility":"list","priority":1}]}`)
	if err := os.WriteFile(h.path("models_cache.json"), cache, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(h.path("config.toml"), []byte("model='native'\n"), 0600); err != nil {
		t.Fatal(err)
	}
	c := &config.Config{File: config.File{Server: config.Server{Host: "127.0.0.1", Port: 12345}}, Routes: map[string]config.Route{
		"a/test": {Slug: "a/test", Model: config.Model{Priority: 2}},
		"b/test": {Slug: "b/test", Model: config.Model{Priority: 5}},
	}}
	c.HiddenModels = map[string]bool{"native": true, "a/test": true}
	initial, err := h.Inspect(c)
	if err != nil {
		t.Fatal(err)
	}
	c.ModelOrder = []string{"b/test", "gone", "native", "a/test"}
	plan, err := h.Inspect(c)
	if err != nil || plan.Revision == initial.Revision {
		t.Fatal("order missing from native preview", err)
	}
	defaults, order := plan.CatalogOrder(c)
	if !slices.Equal(defaults, []string{"new", "a/test", "native", "b/test"}) || !slices.Equal(order, []string{"b/test", "native", "a/test", "new"}) {
		t.Fatalf("unexpected default %v or custom order %v", defaults, order)
	}
	var result struct{ Models []Mode }
	if json.Unmarshal(plan.merged, &result) != nil || len(result.Models) != 5 || !bytes.Contains(plan.merged, []byte(`"extra":9007199254740993`)) {
		t.Fatal("lost catalog entries or metadata")
	}
	for i, slug := range order {
		m := result.Models[i]
		if m.Slug != slug || m.Priority != int64(i) || (m.Visibility == "hide") != c.HiddenModels[slug] {
			t.Errorf("incorrect entry %d: %+v", i, m)
		}
	}
	if m := result.Models[4]; m.Slug != "private" || m.Priority != 9 || m.Visibility != "hide" {
		t.Fatal("native-only model changed")
	}
	c.ModelOrder = nil
	reset, err := h.Inspect(c)
	if err != nil || !bytes.Equal(initial.merged, reset.merged) {
		t.Fatal("default priorities or hidden settings not restored", err)
	}
}

func TestCatalogVisibility(t *testing.T) {
	h := Home(t.TempDir())
	cache := []byte(`{"models":[{"slug":"test","visibility":"list","supported_reasoning_levels":[{"effort":"high"}],"extra":{"id":9007199254740993}},{"slug":"internal","visibility":"hide"}]}`)
	if err := os.WriteFile(h.path("models_cache.json"), cache, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(h.path("config.toml"), []byte("model='test'\n"), 0600); err != nil {
		t.Fatal(err)
	}
	c := &config.Config{File: config.File{Server: config.Server{Host: "127.0.0.1", Port: 12345}}, Routes: map[string]config.Route{
		"a/test": {Slug: "a/test", Model: config.Model{ID: "test"}},
		"b/test": {Slug: "b/test", Model: config.Model{ID: "test"}},
	}}
	initial, err := h.Inspect(c)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = h.Apply(c, initial.Revision); err != nil {
		t.Fatal(err)
	}
	c.HiddenModels = map[string]bool{"test": true, "a/test": true}
	preview, err := h.Inspect(c)
	if err != nil || !preview.Pending || len(preview.Official) != 2 || preview.Official[0].Visibility != "list" {
		t.Fatal("hidden model must remain editable", err)
	}
	if _, err = h.Apply(c, preview.Revision); err != nil {
		t.Fatal(err)
	}
	var published struct{ Models []Mode }
	b, err := os.ReadFile(h.Catalog())
	if err != nil || json.Unmarshal(b, &published) != nil || len(published.Models) != 4 {
		t.Fatal("invalid catalog", err)
	}
	for i, want := range []string{"hide", "hide", "hide", "list"} {
		if published.Models[i].Visibility != want {
			t.Errorf("unexpected visibility for %s", published.Models[i].Slug)
		}
	}
	if !bytes.Contains(b, []byte(`"extra":{"id":9007199254740993}`)) || published.Models[2].Default != "high" || published.Models[3].Default != "high" {
		t.Fatal("metadata or inherited reasoning lost")
	}
	if b, err := os.ReadFile(h.path("models_cache.json")); err != nil || !bytes.Equal(b, cache) {
		t.Fatal("original cache changed")
	}
	c.HiddenModels = nil
	restored, err := h.Inspect(c)
	if err != nil || !restored.Pending || !bytes.Equal(initial.merged, restored.merged) {
		t.Fatal("showing models must restore the original catalog", err)
	}
}

func TestNativeRoundTrip(t *testing.T) {
	h := Home(t.TempDir())
	original := []byte("# 我的配置\r\nmodel_provider='openai'\r\n[features]\r\ncomputer_use=true\r\n[mcp_servers.local]\r\ncommand='preserve'\r\n")
	cache := []byte(`{"identity":"sensitive","models":[{"slug":"gpt-test","service_tiers":[{"id":"priority"},{"id":"ultrafast"}],"supported_reasoning_levels":[{"effort":"ultra"},{"effort":"persistent"}],"multi_agent_version":"v2","unknown":{"flag":true}},{"slug":"hidden","visibility":"hide"}]}`)
	c := &config.Config{File: config.File{Server: config.Server{Host: "127.0.0.1", Port: 12345}}, Routes: map[string]config.Route{"test/x": {Slug: "test/x"}}}
	write := func(path string, b []byte) {
		if err := os.WriteFile(path, b, 0600); err != nil {
			t.Fatal(err)
		}
	}
	write(h.path("models_cache.json"), cache)
	write(h.path("config.toml"), original)
	plan, err := h.Inspect(c)
	if err != nil || plan.Active {
		t.Fatal(err)
	}
	if _, err := h.Apply(c, "stale"); err == nil {
		t.Fatal("revision ignored")
	}
	plan, err = h.Apply(c, plan.Revision)
	if err != nil || !plan.Active {
		t.Fatal(err)
	}
	jsonPlan, _ := json.Marshal(plan)
	if bytes.Contains(jsonPlan, []byte(plan.Prefix)) {
		t.Fatal("local capability disclosed")
	}
	payload, err := os.ReadFile(h.Catalog())
	if err != nil || bytes.Contains(payload, []byte("sensitive")) {
		t.Fatal("cache envelope copied")
	}
	var combined, official rawCatalog
	_ = json.Unmarshal(cache, &official)
	if json.Unmarshal(payload, &combined) != nil || len(combined.Models) != 3 || !bytes.Equal(official.Models[0], combined.Models[0]) || !bytes.Equal(official.Models[1], combined.Models[1]) {
		t.Fatal("metadata changed")
	}
	again, err := h.Inspect(c)
	if err != nil || !again.Active || again.Prefix != plan.Prefix {
		t.Fatal("gateway restart", err)
	}
	if again.Pending || again.Revision != plan.Revision {
		t.Fatal("unstable preview")
	}
	write(h.Catalog(), []byte("external change"))
	if _, err := h.Apply(c, again.Revision); err == nil {
		t.Fatal("external catalog edit overwritten")
	}
	preview, err := h.Inspect(c)
	if err != nil || !preview.Pending {
		t.Fatal("change not visible", err)
	}
	if _, err = h.Apply(c, preview.Revision); err != nil {
		t.Fatal(err)
	}
	if saved, err := os.ReadFile(h.Catalog() + ".bak"); err != nil || string(saved) != "external change" {
		t.Fatal("missing catalog backup")
	}
	current, _ := os.ReadFile(plan.Config)
	if !bytes.HasSuffix(current, original) {
		t.Fatal("unrelated configuration changed")
	}
	changed := append(current, []byte("# new edit\n")...)
	write(plan.Config, changed)
	if _, err = h.Apply(c, plan.Revision); err == nil {
		t.Fatal("external edit not detected")
	}
	write(h.path("models_cache.json"), []byte("broken"))
	if err = h.Restore(); err != nil {
		t.Fatal(err)
	}
	restored, _ := os.ReadFile(plan.Config)
	if !bytes.Equal(restored, append(original, []byte("# new edit\n")...)) {
		t.Fatal("restore lost user changes")
	}
	if err = h.Restore(); err != nil {
		t.Fatal(err)
	}
	write(plan.Config, []byte("openai_base_url='http://localhost:8080'\n"))
	if _, err = h.Inspect(c); err == nil || !strings.Contains(err.Error(), "禁止覆盖") {
		t.Fatal("existing URL overridden")
	}
}
