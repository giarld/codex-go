package quota

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"codex-go/internal/catalog"
	"codex-go/internal/config"
	"codex-go/internal/subscription"
)

type fakeAccounts struct {
	identity *subscription.QuotaIdentity
	model    config.Model
}

func (a *fakeAccounts) QuotaIdentity(id string) (*subscription.QuotaIdentity, error) {
	if id != "chatgpt/abc123" {
		return nil, errors.New("unknown ID")
	}
	return a.identity, nil
}
func (a *fakeAccounts) CheckQuotaEmail(id, email string) error {
	if email != "a@example.test" {
		return errMismatch
	}
	return nil
}
func (a *fakeAccounts) BindQuota(id string, i *subscription.QuotaIdentity) error {
	a.identity = i
	return nil
}

func (a *fakeAccounts) CancelDraft(string) {}
func (a *fakeAccounts) LookupCodex(id string) (config.Route, string, bool) {
	if a.identity == nil || id != "chatgpt/abc123/test" {
		return config.Route{}, "", false
	}
	return config.Route{ProviderID: "chatgpt/abc123", Slug: id, Model: config.Model{ID: "test"}}, "proof", true
}
func (a *fakeAccounts) SaveCodex(id string, i *subscription.QuotaIdentity, models []config.Model) error {
	if models != nil && len(models) == 0 {
		a.model = config.Model{}
		return a.BindQuota(id, i)
	}
	if len(models) != 1 || models[0].ID != "test" {
		return errors.New("models")
	}
	a.model = models[0]
	return a.BindQuota(id, i)
}

type fakeCLI struct {
	ctx                         context.Context
	email, workspace, accountID string
	plan, quotaPlan, modelList  string
	noUsage                     bool
	reads, logout               int
	blocked                     bool
}

func (c *fakeCLI) close() {}
func (c *fakeCLI) wait(id string) error {
	if c.blocked {
		<-c.ctx.Done()
		return errLogin
	}
	if id != "synthetic" {
		return errLogin
	}
	return nil
}
func (c *fakeCLI) call(method string, params, target any) error {
	switch method {
	case "account/login/start":
		return json.Unmarshal([]byte(`{"type":"chatgpt","authUrl":"https://auth.openai.com/oauth/authorize?state=local","loginId":"synthetic"}`), target)
	case "account/read":
		b, _ := json.Marshal(map[string]account{"account": {Type: "chatgpt", Email: c.email, WorkspaceName: c.workspace, PlanType: c.plan}})
		return json.Unmarshal(b, target)
	case "account/rateLimits/read":
		c.reads++
		if c.noUsage {
			return errUsage
		}
		if !params.(map[string]bool)["excludeResetCreditDetails"] {
			panic("unneeded credits")
		}
		if err := json.Unmarshal([]byte(`{"rateLimits":{"limitId":"other","primary":{"usedPercent":99}},"rateLimitsByLimitId":{"codex":{"primary":{"usedPercent":13.5,"windowDurationMins":300,"resetsAt":2000000000},"secondary":{"usedPercent":100,"windowDurationMins":10080},"credits":{"balance":"0"}},"other":{"primary":{"usedPercent":99}}}}`), target); err != nil {
			return err
		}
		u := target.(*usage)
		u.AccountID = c.accountID
		main := u.RateLimitsByLimitID["codex"]
		main.PlanType = c.quotaPlan
		u.RateLimitsByLimitID["codex"] = main
		return nil
	case "model/list":
		if c.modelList != "" {
			return json.Unmarshal([]byte(c.modelList), target)
		}
		return json.Unmarshal([]byte(`{"data":[{"model":"test","id":"test","inputModalities":["text","image"]},{"model":"hidden","hidden":true},{"model":"bad/alias"}]}`), target)
	case "getAuthStatus":
		return json.Unmarshal([]byte(`{"authMethod":"chatgpt","authToken":"isolated-fake"}`), target)
	case "account/logout":
		c.logout++
	default:
		panic("unexpected method " + method)
	}
	return nil
}

func mockService(t *testing.T) (*Service, *fakeCLI) {
	t.Helper()
	root := t.TempDir()
	s := New(filepath.Join(root, "config.toml"), nil)
	s.accounts = &fakeAccounts{}
	c := &fakeCLI{email: "a@example.test", workspace: "Team", accountID: "account1", plan: "plus"}
	s.open = func(ctx context.Context, dir string) (client, error) {
		if filepath.Dir(dir) != s.root || filepath.Base(dir) != "profile-abc123" {
			t.Fatal("unisolated path")
		}
		c.ctx = ctx
		return c, nil
	}
	t.Cleanup(s.Close)
	return s, c
}

func TestQuotaBinding(t *testing.T) {
	s, c := mockService(t)
	const id = "chatgpt/abc123"
	ctx := context.Background()
	if _, err := s.Start("chatgpt/missing"); err == nil {
		t.Fatal("accepted missing account")
	}
	if _, err := s.Start(id); err != nil {
		t.Fatal(err)
	}
	<-s.pending.done
	st := s.State(id)
	if st.Stage != "confirm" || st.Plan != "plus" || st.Challenge == "" || c.reads != 0 {
		t.Fatal("must confirm first")
	}
	if err := s.Refresh(ctx, id, "stale"); err == nil || c.reads != 0 {
		t.Fatal("stale confirmation")
	}
	if err := s.Refresh(ctx, id, st.Challenge); err != nil {
		t.Fatal(err)
	}
	st = s.State(id)
	route, key, ok := s.LookupCodex("chatgpt/abc123/test")
	if !ok {
		t.Fatal("account model missing")
	}
	auth, err := s.Authorize(ctx, route, key, false)
	if err != nil || auth.Token != "isolated-fake" || auth.AccountID != "account1" {
		t.Fatal("incorrect login")
	}
	if err = s.RefreshModels(ctx, id); err != nil || auth.Life.Err() != nil {
		t.Fatal("model refresh interrupted an active session")
	}
	if _, err = s.Authorize(ctx, route, "other", false); err == nil {
		t.Fatal("foreign proof")
	}
	q := st.Limits
	if st.Stage != "bound" || st.Email != "" || st.Challenge != "" || q.Primary == nil || *q.Primary.Used != 13.5 || q.Primary.Minutes != 300 || q.Primary.ResetAt != 2000000000 || *q.Secondary.Used != 100 || *q.Balance != 0 || len(q.Additional) != 1 {
		t.Fatal("bad official limit snapshot")
	}
	b, _ := json.Marshal(st)
	if strings.Contains(string(b), "account1") || strings.Contains(string(b), c.email) {
		t.Fatal("leaked identity")
	}
	if _, err := s.Start(id); err == nil {
		t.Fatal("overwrote binding")
	}
	s.set(id, State{})
	if s.State(id).Stage != "bound" || s.State(id).Plan != "plus" || s.State(id).Limits != nil || c.reads != 1 {
		t.Fatal("local view after restart")
	}
	if err := s.Refresh(ctx, id, ""); err != nil || c.reads != 2 {
		t.Fatal("refresh failed")
	}
	c.workspace = "Different"
	if err := s.Refresh(ctx, id, ""); err != errMismatch || c.reads != 2 || s.State(id).Limits != nil || s.State(id).Plan != "" || auth.Life.Err() == nil {
		t.Fatal("workspace mismatch")
	}
	c.workspace = "Team"
	c.accountID = "account2"
	if err := s.Refresh(ctx, id, ""); err != errMismatch || s.State(id).Limits != nil {
		t.Fatal("account ID mismatch")
	}
	if err := s.Disconnect(ctx, id); err != nil || c.logout != 1 || s.State(id) != nil {
		t.Fatal("disconnect")
	}
}

func TestLinkedToolSearch(t *testing.T) {
	const id = "chatgpt/abc123"
	s, c := mockService(t)
	a := s.accounts.(*fakeAccounts)
	if _, err := s.Start(id); err != nil {
		t.Fatal(err)
	}
	<-s.pending.done
	home, err := s.home(id)
	if err != nil {
		t.Fatal(err)
	}
	write := func(cache string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(home, "models_cache.json"), []byte(cache), 0600); err != nil {
			t.Fatal(err)
		}
	}
	const enabled = `{"models":[{"slug":"test","visibility":"list","supports_search_tool":true},{"slug":"absent","supports_search_tool":true}]}`
	write(enabled)
	if err := s.Refresh(t.Context(), id, s.State(id).Challenge); err != nil || !a.model.SearchTool {
		t.Fatal("login did not save tool search", err)
	}
	// The account vault stores models in JSON. Only the entitled alias may
	// opt in, even with an identically named model under another account.
	var saved config.Model
	raw, err := json.Marshal(a.model)
	if err != nil || json.Unmarshal(raw, &saved) != nil || !saved.SearchTool {
		t.Fatal("capability lost across restart")
	}
	base := &config.Config{Routes: map[string]config.Route{
		"p/test": {Slug: "p/test", ProviderID: "p", Model: saved},
	}}
	b, err := catalog.Render(subscription.Catalog(base, []subscription.View{
		{ID: id, Models: []config.Model{saved}},
		{ID: "chatgpt/other", Models: []config.Model{{ID: "test"}}},
	}))
	var doc struct {
		Models []struct {
			Slug   string
			Search *bool `json:"supports_search_tool"`
		}
	}
	if err != nil || json.Unmarshal(b, &doc) != nil || len(doc.Models) != 3 {
		t.Fatal("invalid catalog", err)
	}
	for _, m := range doc.Models {
		if m.Search == nil || *m.Search != (m.Slug == id+"/test") {
			t.Errorf("unexpected tool search capability for %s", m.Slug)
		}
	}
	for _, cache := range []string{
		`{"models":[{"slug":"test","supports_search_tool":false}]}`,
		`{"models":[{"slug":"test","supports_search_tool":true},{"slug":"test"}]}`,
		`{"models":[{"slug":"test","visibility":"hide","supports_search_tool":true}]}`,
		`{"models":[{"slug":"other","supports_search_tool":true}]}`,
		`{"models":[{"slug":"test","supports_search_tool":"true"}]}`,
		enabled + "invalid",
	} {
		write(cache)
		if err := s.RefreshModels(t.Context(), id); err != nil || a.model.SearchTool {
			t.Errorf("unexpected capability for %s: %v", cache, err)
		}
	}
	write(enabled)
	if err := s.RefreshModels(t.Context(), id); err != nil || !a.model.SearchTool || c.reads != 1 {
		t.Fatal("refresh should restore capability without querying usage", err)
	}
}

func TestLinkedSummaryRefresh(t *testing.T) {
	const id = "chatgpt/abc123"
	s, c := mockService(t)
	a := s.accounts.(*fakeAccounts)
	a.identity = &subscription.QuotaIdentity{Email: c.email, Workspace: c.workspace, AccountID: c.accountID}
	home, err := s.home(id)
	if err != nil {
		t.Fatal(err)
	}
	cache := `{"models":[{"slug":"test","visibility":"list","context_window":250000,"supports_reasoning_summary_parameter":true}]}`
	if err := os.WriteFile(filepath.Join(home, "models_cache.json"), []byte(cache), 0600); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		list string
		want string
	}{
		{`{"data":[{"model":"test"}]}`, "auto"},
		{`{"data":[{"model":"test","supportsReasoningSummaryParameter":false}]}`, "none"},
	} {
		c.modelList = tc.list
		if err := s.RefreshModels(t.Context(), id); err != nil {
			t.Fatal(err)
		}
		cfg := subscription.Catalog(&config.Config{Routes: map[string]config.Route{}}, []subscription.View{{ID: id, Models: []config.Model{a.model}}})
		b, err := catalog.Render(cfg)
		var doc struct {
			Models []struct {
				Summary string `json:"default_reasoning_summary"`
				Window  int64  `json:"context_window"`
			}
		}
		if err != nil || json.Unmarshal(b, &doc) != nil || len(doc.Models) != 1 || doc.Models[0].Summary != tc.want || doc.Models[0].Window != 250000 {
			t.Errorf("want summary %s and window 250000, got %+v (%v)", tc.want, doc.Models, err)
		}
	}
}

func TestLinkedFast(t *testing.T) {
	const id = "chatgpt/abc123"
	s, c := mockService(t)
	c.modelList = `{"data":[{"model":"test","serviceTiers":[{"id":"ultrafast"},{"id":"priority","name":"Fast","description":"synthetic"}],"defaultServiceTier":"priority"}]}`
	if _, err := s.Start(id); err != nil {
		t.Fatal(err)
	}
	<-s.pending.done
	if err := s.Refresh(t.Context(), id, s.State(id).Challenge); err != nil {
		t.Fatal(err)
	}
	a := s.accounts.(*fakeAccounts)
	// Even a third-party route built from the same model must not inherit Fast.
	base := &config.Config{Routes: map[string]config.Route{
		"p/test": {Slug: "p/test", ProviderID: "p", Model: a.model},
	}}
	cfg := subscription.Catalog(base, []subscription.View{
		{ID: id, Models: []config.Model{a.model}},
		{ID: "chatgpt/other", Models: []config.Model{{ID: "test"}}},
	})
	b, err := catalog.Render(cfg)
	var doc struct {
		Models []struct {
			Slug  string
			Tiers []struct{ ID, Name, Description string } `json:"service_tiers"`
		}
	}
	if err != nil || json.Unmarshal(b, &doc) != nil || len(doc.Models) != 3 || strings.Contains(string(b), "default_service_tier") {
		t.Fatalf("unexpected catalog: %s (%v)", b, err)
	}
	for _, row := range doc.Models {
		if row.Slug == id+"/test" {
			if len(row.Tiers) != 1 || row.Tiers[0].ID != "priority" || row.Tiers[0].Name != "Fast" || row.Tiers[0].Description == "" {
				t.Errorf("missing Fast tier: %+v", row)
			}
		} else if row.Tiers != nil {
			t.Errorf("leaked linked tiers: %+v", row)
		}
	}
}

func TestLinkedFastRefresh(t *testing.T) {
	const id = "chatgpt/abc123"
	s, c := mockService(t)
	a := s.accounts.(*fakeAccounts)
	a.identity = &subscription.QuotaIdentity{Email: c.email, Workspace: c.workspace, AccountID: c.accountID}
	home, err := s.home(id)
	if err != nil {
		t.Fatal(err)
	}
	const cached = `{"slug":"test","visibility":"list","context_window":272000,"service_tiers":[{"id":"priority"}]}`
	for _, tc := range []struct {
		name, listed, cache string
		fast                bool
		window              int64
	}{
		{"same profile", "", cached, true, 272000},
		{"withdrawn", `,"serviceTiers":[]`, cached, false, 272000},
		{"null", `,"serviceTiers":null`, cached, false, 272000},
		{"malformed list", `,"serviceTiers":["priority"]`, cached, false, 272000},
		{"malformed cache", "", strings.Replace(cached, `"priority"`, "1", 1), false, 272000},
		{"different tier", `,"serviceTiers":[{"id":"ultrafast"}]`, cached, false, 272000},
		{"listed only", `,"serviceTiers":[{"id":"priority"}]`, "", true, 0},
		{"no declaration", "", "", false, 0},
		{"legacy only", `,"additionalSpeedTiers":["fast"]`, "", false, 0},
		{"wrong id", `,"serviceTiers":[{"id":"fast"}]`, "", false, 0},
		{"ambiguous", "", cached + "," + cached, false, 0},
		{"hidden", "", strings.Replace(cached, "list", "hide", 1), false, 0},
		{"other model", "", strings.Replace(cached, "test", "other", 1), false, 0},
	} {
		c.modelList = `{"data":[{"model":"test"` + tc.listed + `}]}`
		cache := `{"models":[` + tc.cache + `]}`
		if err := os.WriteFile(filepath.Join(home, "models_cache.json"), []byte(cache), 0600); err != nil {
			t.Fatal(err)
		}
		if err := s.RefreshModels(t.Context(), id); err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		if got := a.model; got.Fast != tc.fast || got.Window != tc.window {
			t.Errorf("%s: Fast=%v window=%d, want %v and %d", tc.name, got.Fast, got.Window, tc.fast, tc.window)
		}
	}
}

func TestLinkedContextWindow(t *testing.T) {
	const id = "chatgpt/abc123"
	s, _ := mockService(t)
	if _, err := s.Start(id); err != nil {
		t.Fatal(err)
	}
	<-s.pending.done
	home, err := s.home(id)
	if err != nil {
		t.Fatal(err)
	}
	write := func(cache string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(home, "models_cache.json"), []byte(cache), 0600); err != nil {
			t.Fatal(err)
		}
	}
	write(`{"models":[{"slug":"test","visibility":"list","context_window":272000,"max_context_window":872000,
		"effective_context_window_percent":95,"supports_experimental_context":true,"auto_compact_token_limit":222000,
		"supports_search_tool":true},{"slug":"unlisted","context_window":999999}]}`)
	if err := s.Refresh(t.Context(), id, s.State(id).Challenge); err != nil {
		t.Fatal(err)
	}
	a := s.accounts.(*fakeAccounts)
	saved := a.model
	if !saved.SearchTool || saved.Window != 272000 || saved.MaxWindow != 872000 {
		t.Fatalf("missing linked capabilities on login: %+v", saved)
	}

	// An identically named primary model, another account, and a provider
	// must neither contribute to nor inherit this profile's capabilities.
	base := &config.Config{Routes: map[string]config.Route{
		"p/test": {Slug: "p/test", ProviderID: "p", Model: saved},
	}}
	cfg := subscription.Catalog(base, []subscription.View{
		{ID: id, Models: []config.Model{saved}},
		{ID: "chatgpt/other", Models: []config.Model{{ID: "test"}}},
	})
	b, err := catalog.RenderWithPresets(cfg, map[string]catalog.Preset{"test": {Window: 999999}})
	type entry struct {
		Slug         string
		Window       int64 `json:"context_window"`
		Max          int64 `json:"max_context_window"`
		Percent      int64 `json:"effective_context_window_percent"`
		Experimental bool  `json:"supports_experimental_context"`
		Compact      int64 `json:"auto_compact_token_limit"`
	}
	var doc struct{ Models []entry }
	if err != nil || json.Unmarshal(b, &doc) != nil || len(doc.Models) != 3 {
		t.Fatal("invalid catalog", err)
	}
	want := map[string]entry{
		id + "/test":         {id + "/test", 272000, 872000, 95, true, 222000},
		"chatgpt/other/test": {"chatgpt/other/test", catalog.DefaultWindow, catalog.DefaultWindow, 0, false, 0},
		"p/test":             {"p/test", 272000, 272000, 0, false, 0},
	}
	for _, got := range doc.Models {
		if got != want[got.Slug] {
			t.Errorf("got %+v, want %+v", got, want[got.Slug])
		}
	}

	for _, tc := range []struct {
		cache                  string
		window, limit, percent int64
	}{
		{`{"models":[{"slug":"test","context_window":500000,"max_context_window":872000,"effective_context_window_percent":97}]}`, 500000, 872000, 97},
		{`{"models":[{"slug":"test","max_context_window":64000}]}`, 64000, 64000, 0},
		{`{"models":[{"slug":"test","context_window":64000,"effective_context_window_percent":101}]}`, 64000, 0, 0},
		{`{"models":[{"slug":"test","context_window":98000,"max_context_window":64000}]}`, 64000, 64000, 0},
		{`{"models":[{"slug":"test","context_window":-1,"max_context_window":-2}]}`, 0, 0, 0},
		{`{"models":[{"slug":"test","context_window":4000},{"slug":"test"},{"slug":"test","context_window":7000}]}`, 0, 0, 0},
		{`{"models":[{"slug":"test","context_window":500000,"visibility":"hide"}]}`, 0, 0, 0},
		{`{"models":[{"slug":"other","context_window":500000}]}`, 0, 0, 0},
		{`{"models":[{"slug":"test","context_window":500000}]}invalid`, 0, 0, 0},
	} {
		write(tc.cache)
		if err := s.RefreshModels(t.Context(), id); err != nil {
			t.Fatal(err)
		}
		got := a.model
		if got.Window != tc.window || got.MaxWindow != tc.limit || got.EffectiveWindowPercent != tc.percent || got.ExperimentalContext || got.AutoCompactTokenLimit != 0 {
			t.Errorf("unexpected metadata after refreshing %s: %+v", tc.cache, got)
		}
	}
}

type pagedModels struct{ fakeCLI }

func (c *pagedModels) call(method string, params, target any) error {
	if method != "model/list" {
		return errCLI
	}
	if params.(map[string]any)["cursor"] == nil {
		return json.Unmarshal([]byte(`{"data":[{"model":"test","supportsSearchTool":false}],"nextCursor":"more"}`), target)
	}
	return json.Unmarshal([]byte(`{"data":[{"id":"second","supportsSearchTool":true},{"id":"other"}]}`), target)
}

func TestModelListToolSearchPrecedence(t *testing.T) {
	home := t.TempDir()
	cache := `{"models":[{"slug":"test","supports_search_tool":true},{"slug":"other","supports_search_tool":true}]}`
	if err := os.WriteFile(filepath.Join(home, "models_cache.json"), []byte(cache), 0600); err != nil {
		t.Fatal(err)
	}
	list, err := models(&pagedModels{}, home)
	if err != nil || len(list) != 3 || list[0].SearchTool || !list[1].SearchTool || !list[2].SearchTool {
		t.Fatal("explicit capability should override per-model fallback", err)
	}
}
func TestPlanDisplay(t *testing.T) {
	const id = "chatgpt/abc123"
	s, c := mockService(t)
	ctx := t.Context()
	c.noUsage = true
	c.plan = "ProLite"
	if _, err := s.Start(id); err != nil {
		t.Fatal(err)
	}
	<-s.pending.done
	if err := s.Refresh(ctx, id, s.State(id).Challenge); err != nil {
		t.Fatal(err)
	}
	if st := s.State(id); st.Plan != "prolite" || st.Limits != nil || st.Error == "" {
		t.Fatal("missing account tier when usage unavailable")
	}
	c.noUsage = false
	c.quotaPlan = "promax"
	if err := s.Refresh(ctx, id, ""); err != nil {
		t.Fatal(err)
	}
	if st := s.State(id); st.Plan != "promax" || st.Limits == nil {
		t.Fatal("new Codex quota tier not picked up")
	}
	s.set(id, State{})
	if st := s.State(id); st.Plan != "promax" || st.Limits != nil {
		t.Fatal("plan not restored")
	}
	c.plan = "pro"
	if err := s.RefreshModels(ctx, id); err != nil {
		t.Fatal(err)
	}
	if s.State(id).Plan != "pro" || c.reads != 2 {
		t.Fatal("model refresh did not reuse account plan")
	}
	c.plan, c.quotaPlan = "unknown", "self_serve_business_prolite"
	if err := s.Refresh(ctx, id, ""); err != nil {
		t.Fatal(err)
	}
	if s.State(id).Plan != "" {
		t.Fatal("unknown or business plan mislabelled as personal")
	}
}

type twoProfiles struct{ *fakeAccounts }

func (a twoProfiles) QuotaIdentity(id string) (*subscription.QuotaIdentity, error) {
	if id == "chatgpt/other" {
		return &subscription.QuotaIdentity{Email: "b@example.test"}, nil
	}
	return a.fakeAccounts.QuotaIdentity(id)
}

func TestProfileOperationsAreIndependent(t *testing.T) {
	s, c := mockService(t)
	const id = "chatgpt/abc123"
	a := s.accounts.(*fakeAccounts)
	a.identity = &subscription.QuotaIdentity{Email: c.email, Workspace: c.workspace, AccountID: c.accountID}
	s.accounts = twoProfiles{a}
	route, key, _ := s.LookupCodex(id + "/test")
	auth, err := s.Authorize(t.Context(), route, key, false)
	if err != nil {
		t.Fatal(err)
	}
	entered, release := make(chan struct{}), make(chan struct{})
	open := s.open
	s.open = func(ctx context.Context, home string) (client, error) {
		if filepath.Base(home) == "profile-other" {
			close(entered)
			<-release
			return nil, errCLI
		}
		return open(ctx, home)
	}
	done := make(chan error, 1)
	go func() { done <- s.RefreshModels(t.Context(), "chatgpt/other") }()
	defer func() {
		close(release)
		if err := <-done; err != errCLI {
			t.Errorf("blocked refresh: %v", err)
		}
	}()
	<-entered
	result := make(chan error, 1)
	go func() {
		_, err := s.Authorize(t.Context(), route, key, false)
		result <- err
	}()
	select {
	case err := <-result:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("unrelated model refresh blocked a cached authorization")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
	defer cancel()
	go func() { result <- s.RefreshModels(ctx, "chatgpt/other") }()
	select {
	case err := <-result:
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatal("same profile did not wait for the active operation", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("profile wait ignored cancellation")
	}
	if err := s.Disconnect(t.Context(), id); err != nil || auth.Life.Err() == nil {
		t.Fatal("disconnect did not revoke the cached session", err)
	}
}

func TestCloseDrainsProfile(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s, c := mockService(t)
		const id = "chatgpt/abc123"
		s.accounts.(*fakeAccounts).identity = &subscription.QuotaIdentity{Email: c.email, Workspace: c.workspace}
		route, key, _ := s.LookupCodex(id + "/test")
		entered, resume := make(chan struct{}), make(chan struct{})
		s.open = func(context.Context, string) (client, error) {
			close(entered)
			<-resume
			return c, nil
		}
		var life context.Context
		go func() {
			auth, err := s.Authorize(t.Context(), route, key, false)
			if err != nil {
				t.Error(err)
			}
			life = auth.Life
		}()
		<-entered
		go s.Close()
		synctest.Wait()
		close(resume)
		synctest.Wait()
		if life == nil || life.Err() == nil {
			t.Fatal("in-flight authorization survived shutdown")
		}
		if _, err := s.Authorize(t.Context(), route, key, false); err == nil {
			t.Fatal("closed service allowed new sessions")
		}
	})
}

func TestExistingLoginPlan(t *testing.T) {
	s, c := mockService(t)
	id := "chatgpt/abc123"
	f := s.accounts.(*fakeAccounts)
	f.identity = &subscription.QuotaIdentity{Email: c.email, Workspace: c.workspace, AccountID: c.accountID}
	r, k, _ := s.LookupCodex(id + "/test")
	if _, err := s.Authorize(t.Context(), r, k, false); err != nil {
		t.Fatal(err)
	}
	if s.State(id).Plan != "plus" || f.identity.Plan != "" || c.reads != 0 {
		t.Fatal("old binding should learn the plan without writing or querying usage")
	}
	if err := s.Refresh(t.Context(), id, ""); err != nil || f.identity.Plan != "plus" {
		t.Fatal("old binding not updated on refresh")
	}
}

func TestWrongAndCanceledLogin(t *testing.T) {
	s, c := mockService(t)
	const id = "chatgpt/abc123"
	c.email = "other@example.test"
	if _, err := s.Start(id); err != nil {
		t.Fatal(err)
	}
	<-s.pending.done
	if s.State(id).Stage != "failed" || c.reads != 0 {
		t.Fatal("accepted wrong email")
	}
	if err := s.Disconnect(context.Background(), id); err != nil {
		t.Fatal(err)
	}
	c.blocked = true
	if _, err := s.Start(id); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Start(id); err == nil {
		t.Fatal("concurrent login")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if err := s.Disconnect(ctx, id); err != nil || s.State(id) != nil {
		t.Fatal("cancel failed")
	}
	for _, id := range []string{"chatgpt/../abc", "chatgpt/", "chatgpt/c:/a", "../foo", "chatgpt/abc/def"} {
		if _, err := s.home(id); err == nil {
			t.Fatal("accepted bad path")
		}
	}
}

func TestQuotaIdentityMismatch(t *testing.T) {
	s, c := mockService(t)
	const id = "chatgpt/abc123"
	ctx := t.Context()
	s.accounts.(*fakeAccounts).identity = &subscription.QuotaIdentity{Email: c.email, Workspace: c.workspace, AccountID: c.accountID, Plan: c.plan}
	route, key, _ := s.LookupCodex(id + "/test")
	auth, err := s.Authorize(ctx, route, key, false)
	if err != nil {
		t.Fatal(err)
	}
	c.accountID = "account2" // Same email and workspace display name.
	if err = s.Refresh(ctx, id, ""); err != errMismatch || auth.Life.Err() == nil {
		t.Fatal("expected the current session to be revoked")
	}
	s.set(id, State{}) // Reconstruct from persisted binding metadata.
	if st := s.State(id); st.Error == "" || st.Plan != "" {
		t.Error("lost identity warning")
	}
	for _, force := range []bool{false, true} {
		if _, err = s.Authorize(ctx, route, key, force); !errors.Is(err, errMismatch) {
			t.Errorf("reauthorized wrong workspace (force=%v): %v", force, err)
		}
	}
	if err = s.RefreshModels(ctx, id); !errors.Is(err, errMismatch) {
		t.Errorf("model refresh accepted wrong workspace: %v", err)
	}
	c.noUsage = true
	if err = s.Refresh(ctx, id, ""); err == nil {
		t.Fatal("expected usage read to fail")
	}
	if _, err = s.Authorize(ctx, route, key, false); !errors.Is(err, errMismatch) {
		t.Error("failed refresh lifted mismatch block")
	}
	c.noUsage = false
	c.accountID = "account1"
	if err = s.Refresh(ctx, id, ""); err != nil {
		t.Fatal(err)
	}
	if _, err = s.Authorize(ctx, route, key, false); err != nil {
		t.Fatalf("matching identity did not restore access: %v", err)
	}
}

func TestRefreshEmptyModelList(t *testing.T) {
	s, c := mockService(t)
	const id = "chatgpt/abc123"
	ctx := t.Context()
	a := s.accounts.(*fakeAccounts)
	if _, err := s.Start(id); err != nil {
		t.Fatal(err)
	}
	<-s.pending.done
	challenge := s.State(id).Challenge
	c.modelList = `{"data":[]}`
	if err := s.Refresh(ctx, id, challenge); err != errEmptyModels || a.identity != nil {
		t.Fatalf("initial login accepted an empty catalog: %v", err)
	}
	c.modelList = ""
	if err := s.Refresh(ctx, id, challenge); err != nil {
		t.Fatal(err)
	}
	route, key, _ := s.LookupCodex(id + "/test")
	for _, bad := range []string{`{}`, `{"data":null}`, `{"data":[{}]}`, `{"data":`} {
		c.modelList = bad
		if err := s.RefreshModels(ctx, id); err != errModels || a.model.ID != "test" {
			t.Fatalf("malformed list %s replaced previous models: %v", bad, err)
		}
	}
	for _, empty := range []string{`{"data":[],"nextCursor":null}`, `{"data":[{"model":"test","hidden":true}]}`} {
		auth, err := s.Authorize(ctx, route, key, false)
		if err != nil {
			t.Fatal(err)
		}
		c.modelList = empty
		if err = s.RefreshModels(ctx, id); err != errEmptyModels || a.model.ID != "" || a.identity == nil || auth.Life.Err() == nil {
			t.Errorf("empty list %s did not withdraw the old model and retain binding: %v", empty, err)
		}
		c.modelList = ""
		if err = s.RefreshModels(ctx, id); err != nil || a.model.ID != "test" {
			t.Fatalf("failed to restore models: %v", err)
		}
	}
}
