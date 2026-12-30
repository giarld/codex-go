package admin

import (
	"bytes"
	"encoding/json"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"codex-go/configs"
	"codex-go/internal/integration"
	"codex-go/internal/proxy"
)

type fakeStartup struct {
	enabled bool
	writes  int
	err     error
}

func (f *fakeStartup) Enabled() (bool, error) { return f.enabled, f.err }
func (f *fakeStartup) Set(v bool) error {
	if f.err != nil {
		return f.err
	}
	f.enabled = v
	f.writes++
	return nil
}

func TestLanguageFallback(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, ".ui-language"), []byte("unknown"), 0600); err != nil {
		t.Fatal(err)
	}
	if got := newLanguage(dir).Current(); got != "zh-CN" {
		t.Fatalf("invalid preference selected %q", got)
	}
	// A failed write must not switch the running menu or future pages.
	lang := newLanguage(filepath.Join(dir, "missing"))
	if lang.set("en") == nil || lang.Current() != "zh-CN" {
		t.Fatal("unsaved language took effect")
	}
	select {
	case <-lang.Changed():
		t.Fatal("tray notified after failed write")
	default:
	}
}

func TestAdministration(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.toml")
	legacy := bytes.Join([][]byte{configs.Example, configs.LegacyProviders}, nil)
	if err := os.WriteFile(path, legacy, 0600); err != nil {
		t.Fatal(err)
	}
	g, err := proxy.NewManaged(path, strings.Repeat("x", 48))
	if err != nil {
		t.Fatal(err)
	}
	defer g.Close()
	nativeDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(nativeDir, "config.toml"), []byte("model='native'\n"), 0600); err != nil {
		t.Fatal(err)
	}
	startup := &fakeStartup{}
	s := New(g, integration.Home(nativeDir), "root", "1.2.3-test", startup)
	defer s.Close()
	token := ""
	post := func(action, body string, want int) string {
		r := httptest.NewRequest("POST", "/admin/api/"+action, strings.NewReader(body))
		r.Host = g.Addr()
		r.Header.Set("Origin", "http://"+r.Host)
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("X-Codex-Go", "admin")
		r.Header.Set("X-Session", token)
		w := httptest.NewRecorder()
		s.ServeHTTP(w, r)
		if w.Code != want {
			t.Fatalf("%s: %d %s", action, w.Code, w.Body.String())
		}
		return w.Body.String()
	}
	post("state", "{}", 401)
	post("update", "{}", 401)
	post("language", `{"Language":"en"}`, 401)
	post("usage", `{"Hours":72}`, 401)
	post("stop", `{"Confirm":true}`, 401)
	post("autostart", `{"Confirm":true,"Enabled":true}`, 401)
	body := `{"Ticket":"` + Ticket("root") + `"}`
	var login struct{ Session string }
	if json.Unmarshal([]byte(post("login", body, 200)), &login) != nil || login.Session == "" {
		t.Fatal("login failed")
	}
	token = login.Session
	post("login", body, 401)
	checkLanguage := func(want string) {
		t.Helper()
		for _, path := range []string{"/admin", "/admin/stats"} {
			r := httptest.NewRequest("GET", path, nil)
			r.Host = g.Addr()
			w := httptest.NewRecorder()
			s.ServeHTTP(w, r)
			if w.Code != 200 || !strings.Contains(w.Body.String(), `<html lang="`+want+`">`) {
				t.Fatalf("%s: expected %s before authentication", path, want)
			}
		}
		if got := newLanguage(dir).Current(); got != want {
			t.Fatalf("reopened with language %q, want %q", got, want)
		}
	}
	post("language", `{"Language":"fr"}`, 400)
	post("language", `{}`, 400)
	checkLanguage("zh-CN")
	if _, err := os.Stat(filepath.Join(dir, ".ui-language")); !os.IsNotExist(err) {
		t.Fatal("preference written without a valid authenticated request")
	}
	post("language", `{"Language":"en"}`, 200)
	checkLanguage("en")
	select {
	case <-s.Language.Changed():
	default:
		t.Fatal("tray was not notified")
	}
	post("language", `{"Language":"zh-CN"}`, 200)
	checkLanguage("zh-CN")
	post("restore", "{}", 409)
	state := post("state", "{}", 200)
	post("autostart", `{"Confirm":true}`, 409)
	post("autostart", `{"Enabled":true}`, 409)
	post("autostart", `{"Confirm":true,"Enabled":true,"Path":"other"}`, 400)
	if startup.writes != 0 || !strings.Contains(state, `"autostart":false`) {
		t.Fatal("startup modified without consent")
	}
	for _, value := range []string{"true", "false"} {
		result := post("autostart", `{"Confirm":true,"Enabled":`+value+`}`, 200)
		if !strings.Contains(result, `"autostart":`+value) {
			t.Fatal("startup state not refreshed")
		}
	}
	startup.err = os.ErrPermission
	post("autostart", `{"Confirm":true,"Enabled":true}`, 409)
	if !strings.Contains(post("state", "{}", 200), `"autostartIssue":"`+startup.err.Error()) {
		t.Fatal("missing startup issue")
	}
	startup.err = nil
	post("usage", `{"Hours":720}`, 400)
	var report struct {
		Step   int               `json:"step_minutes"`
		Points []json.RawMessage `json:"points"`
	}
	if json.Unmarshal([]byte(post("usage", `{"Hours":72}`, 200)), &report) != nil || report.Step != 60 || len(report.Points) != 72 || strings.Contains(state, `"points":`) {
		t.Fatal("expected hourly chart data only on the authenticated statistics endpoint")
	}
	if !strings.Contains(state, `"version":"1.2.3-test"`) {
		t.Fatal("admin state missing running gateway version")
	}
	if !strings.Contains(state, `"providers":{}`) {
		t.Fatal("untouched legacy examples appeared in admin state")
	}
	if data, err := os.ReadFile(path); err != nil || !bytes.Equal(data, legacy) {
		t.Fatal("viewing admin state rewrote the original configuration")
	}
	r := httptest.NewRequest("POST", "/admin/api/state", strings.NewReader("{}"))
	r.Host = g.Addr()
	r.Header.Set("Origin", "https://other.invalid")
	r.Header.Set("X-Session", token)
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("X-Codex-Go", "admin")
	w := httptest.NewRecorder()
	s.ServeHTTP(w, r)
	if w.Code != 403 {
		t.Fatal("cross origin")
	}
	cache := []byte(`{"models":[{"slug":"native","visibility":"list"},{"slug":"internal","visibility":"hide"}]}`)
	if err := os.WriteFile(filepath.Join(nativeDir, "models_cache.json"), cache, 0600); err != nil {
		t.Fatal(err)
	}
	// A primary account alone can publish its official catalog.
	official, err := s.home.Inspect(g.Config())
	if err != nil {
		t.Fatal(err)
	}
	revisions := `"Revision":"` + official.Revision + `","GatewayRevision":"` + g.Config().Revision + `"`
	post("integrate", `{`+revisions+`}`, 409)
	post("integrate", `{"Confirm":true,`+revisions+`}`, 200)
	if data, err := os.ReadFile(official.Catalog); err != nil || !bytes.Equal(data, cache) {
		t.Fatal("expected only the official catalog", err)
	}
	post("restore", `{"Confirm":true}`, 200)
	t.Setenv("MOCK_KEY", "fake-secret-never-return")
	b := `{"ID":"fake","Revision":"` + g.Config().Revision + `","Provider":{"Type":"openai-responses","Name":"Test","Enabled":true,"BaseURL":"https://example.org/v1","KeyEnv":"MOCK_KEY","Models":[{"ID":"name","Enabled":true}]}}`
	if strings.Contains(post("save", b, 200), "fake-secret-never-return") {
		t.Fatal("credential exposed")
	}
	post("save", b, 409)
	if data, err := os.ReadFile(path + ".bak"); err != nil || !bytes.Equal(data, legacy) {
		t.Fatal("missing original configuration backup")
	}
	if data, err := os.ReadFile(path); err != nil || bytes.Contains(data, []byte(".example.invalid")) || len(g.Config().Providers) != 1 {
		t.Fatal("retired examples returned after save")
	}
	before := g.Config()
	hide := `{"ID":"fake/name","Visible":false,"Revision":"` + before.Revision + `"}`
	post("visibility", strings.Replace(hide, "fake/name", "unknown", 1), 409)
	post("visibility", strings.Replace(hide, `"Visible":false,`, "", 1), 409)
	post("visibility", hide, 200)
	if before.HiddenModels["fake/name"] || !g.Config().HiddenModels["fake/name"] || len(g.Config().Routes) != 1 {
		t.Fatal("hiding a model changed an existing snapshot or removed its route")
	}
	post("visibility", hide, 409)
	post("reload", "{}", 200)
	hidden := g.Config()
	if !hidden.HiddenModels["fake/name"] {
		t.Fatal("visibility lost on reload")
	}
	post("visibility", `{"ID":"fake/name","Visible":true,"Revision":"`+hidden.Revision+`"}`, 200)
	if !hidden.HiddenModels["fake/name"] || len(g.Config().HiddenModels) != 0 {
		t.Fatal("showing a model did not preserve snapshot isolation")
	}
	revision := g.Config().Revision
	order := func(ids string, want int) {
		t.Helper()
		post("order", `{"Revision":"`+revision+`","Order":`+ids+`}`, want)
	}
	for _, invalid := range []string{`null`, `["fake/name"]`, `["native","native"]`, `["internal","fake/name"]`} {
		order(invalid, 409)
	}
	order(`["fake/name","native"]`, 200)
	order(`[]`, 409)
	post("reload", "{}", 200)
	if !slices.Equal(g.Config().ModelOrder, []string{"fake/name", "native"}) {
		t.Fatal("model order not saved")
	}
	revision = g.Config().Revision
	order(`[]`, 200)
	if len(g.Config().ModelOrder) != 0 {
		t.Fatal("custom order not reset")
	}
	preview, err := s.home.Inspect(g.Config())
	if err != nil {
		t.Fatal(err)
	}
	post("integrate", `{"Confirm":true,"Revision":"`+preview.Revision+`","GatewayRevision":"`+g.Config().Revision+`"}`, 200)
	active, err := s.home.Inspect(g.Config())
	if err != nil || !active.Active {
		t.Fatal("native integration not active", err)
	}
	post("stop", "{}", 409)
	select {
	case <-g.Done():
		t.Fatal("stopped without confirmation")
	default:
	}
	post("stop", `{"Confirm":true}`, 200)
	select {
	case <-g.Done():
	default:
		t.Fatal("confirmed stop did not signal shutdown")
	}
	after, err := s.home.Inspect(g.Config())
	if err != nil || !after.Active || after.Revision != active.Revision {
		t.Fatal("stop changed native configuration or catalog", err)
	}
	s.auth.live[token] = time.Now().Add(-time.Second)
	post("state", "{}", 401)
}
