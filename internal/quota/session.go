package quota

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"io"
	"os"
	"regexp"
	"slices"
	"strings"
	"time"

	"codex-go/internal/config"
	"codex-go/internal/proxy"
	"codex-go/internal/subscription"
)

type session struct {
	life    context.Context
	cancel  context.CancelFunc
	binding loginBinding
	worker  *authWorker
	token   string
	until   time.Time
	expiry  *time.Timer
}

// Exclude the display-only plan. Identity and proof must match even when
// the account ID is learned later by an explicit usage refresh.
type loginBinding struct {
	proof, email, workspace, accountID string
}

const tokenTTL = 2 * time.Minute

var validModel = regexp.MustCompile("^[a-zA-Z0-9][a-zA-Z0-9_.:-]{0,254}$")
var errModels = errors.New("未能获取 Codex 模型，请检查账号和工作区后重试")
var errEmptyModels = errors.New("当前工作区没有可用的 Codex 模型，请核对订阅和工作区权限")

// model/list determines eligibility. Only the same profile's model cache
// may supply missing capabilities, never the primary account's catalog.
type cachedModel struct {
	Slug                   string         `json:"slug"`
	Visibility             string         `json:"visibility"`
	SearchTool             bool           `json:"supports_search_tool"`
	Summary                bool           `json:"supports_reasoning_summary_parameter"`
	ServiceTiers           jsontext.Value `json:"service_tiers"`
	Window                 int64          `json:"context_window"`
	MaxWindow              int64          `json:"max_context_window"`
	EffectiveWindowPercent int64          `json:"effective_context_window_percent"`
	ExperimentalContext    bool           `json:"supports_experimental_context"`
	AutoCompactTokenLimit  int64          `json:"auto_compact_token_limit"`
}

func cachedModels(home string) map[string]cachedModel {
	f, err := os.OpenInRoot(home, "models_cache.json")
	if err != nil {
		return nil
	}
	defer f.Close()
	var cache struct {
		Models []cachedModel `json:"models"`
	}
	r := &io.LimitedReader{R: f, N: (32 << 20) + 1}
	if json.UnmarshalRead(r, &cache) != nil || r.N == 0 {
		return nil
	}
	byID := make(map[string]cachedModel, len(cache.Models))
	for _, m := range cache.Models {
		if _, duplicate := byID[m.Slug]; duplicate || (m.Visibility != "" && m.Visibility != "list") {
			// Keep a sentinel so a third copy cannot restore an ambiguous match.
			byID[m.Slug] = cachedModel{}
			continue
		}
		byID[m.Slug] = m
	}
	return byID
}

type listedCapabilities struct {
	SupportsSearchTool                *bool
	SupportsReasoningSummaryParameter *bool
	ServiceTiers                      jsontext.Value
}

// Decode this optional field separately so an unfamiliar tier format can't
// invalidate a whole model list or the profile's context window settings.
func supportsFast(raw jsontext.Value) bool {
	type tier struct {
		ID string `json:"id"`
	}
	var tiers []tier
	return len(raw) != 0 && json.Unmarshal(raw, &tiers) == nil && slices.Contains(tiers, tier{ID: "priority"})
}

func (meta cachedModel) apply(m *config.Model, listed listedCapabilities) {
	m.SearchTool = meta.SearchTool
	if listed.SupportsSearchTool != nil {
		m.SearchTool = *listed.SupportsSearchTool
	}
	m.Summary = meta.Summary
	if listed.SupportsReasoningSummaryParameter != nil {
		m.Summary = *listed.SupportsReasoningSummaryParameter
	}

	// An explicit empty list withdraws Fast even if the cache still advertises it.
	tiers := listed.ServiceTiers
	if tiers == nil {
		tiers = meta.ServiceTiers
	}
	m.Fast = supportsFast(tiers)

	m.Window = max(0, meta.Window)
	m.MaxWindow = max(0, meta.MaxWindow)
	if m.MaxWindow > 0 && (m.Window == 0 || m.Window > m.MaxWindow) {
		m.Window = m.MaxWindow
	}
	if m.Window == 0 {
		return
	}
	if meta.EffectiveWindowPercent > 0 && meta.EffectiveWindowPercent <= 100 {
		m.EffectiveWindowPercent = meta.EffectiveWindowPercent
	}
	m.ExperimentalContext = meta.ExperimentalContext
	m.AutoCompactTokenLimit = max(0, meta.AutoCompactTokenLimit)
}

func models(c client, home string) ([]config.Model, error) {
	var result []config.Model
	var invalid bool
	listed := map[string]listedCapabilities{}
	cursor := ""
	for page := 0; page < 20; page++ {
		var r struct {
			Data []struct {
				ID, Model, DisplayName, DefaultReasoningEffort string
				Hidden                                         bool
				InputModalities                                []string
				listedCapabilities
				SupportedReasoningEfforts []struct{ ReasoningEffort string }
			}
			NextCursor string
		}
		params := map[string]any{"limit": 100, "includeHidden": false}
		if cursor != "" {
			params["cursor"] = cursor
		}
		if c.call("model/list", params, &r) != nil || r.Data == nil {
			return nil, errModels
		}
		for _, v := range r.Data {
			id := v.Model
			if id == "" {
				id = v.ID
			}
			if _, seen := listed[id]; v.Hidden || seen {
				continue
			}
			if !validModel.MatchString(id) {
				invalid = true
				continue
			}
			listed[id] = v.listedCapabilities
			x := config.Model{ID: id, DisplayName: v.DisplayName, Enabled: true, Image: slices.Contains(v.InputModalities, "image"), Priority: int32(len(result))}
			if x.DisplayName == "" {
				x.DisplayName = id
			}
			for _, opt := range v.SupportedReasoningEfforts {
				e := opt.ReasoningEffort
				if config.ValidEffort(e) && !slices.Contains(x.Efforts, e) {
					x.Efforts = append(x.Efforts, e)
				}
			}
			if slices.Contains(x.Efforts, v.DefaultReasoningEffort) {
				x.Default = v.DefaultReasoningEffort
			}
			result = append(result, x)
		}
		if r.NextCursor == "" {
			if len(result) == 0 {
				if invalid {
					return nil, errModels
				}
				// SaveCodex distinguishes a confirmed empty list from no update (nil).
				return []config.Model{}, nil
			}
			cached := cachedModels(home)
			for i := range result {
				m := &result[i]
				cached[m.ID].apply(m, listed[m.ID])
			}
			return result, nil
		}
		if cursor == r.NextCursor {
			break
		}
		cursor = r.NextCursor
	}
	return nil, errModels
}

// Use the app-server's managed ChatGPT session. Do not read any credential
// files, accept an API key, or return a token through the admin API.
func inferenceToken(c client, refresh bool) (string, error) {
	var v struct{ AuthMethod, AuthToken string }
	if c.call("getAuthStatus", map[string]bool{"includeToken": true, "refreshToken": refresh}, &v) != nil || v.AuthMethod != "chatgpt" || v.AuthToken == "" || strings.ContainsAny(v.AuthToken, " \r\n\t") {
		return "", errors.New("当前 Codex 登录无法提供模型授权，请更新官方 Codex 或重新登录")
	}
	return v.AuthToken, nil
}

func (s *Service) activate(c client, id, home string, identity subscription.QuotaIdentity) error {
	u, err := readUsage(c, identity)
	if err != nil && err != errUsage {
		return err
	}
	identity.Plan = u.plan
	st := State{Stage: "bound", Workspace: identity.Workspace, Plan: identity.Plan}
	if err == nil {
		identity.AccountID = u.AccountID
		st.Limits = u.limits()
	} else {
		st.Error = err.Error()
	}
	list, err := models(c, home)
	if err != nil {
		return err
	}
	if len(list) == 0 {
		return errEmptyModels
	}
	token, err := inferenceToken(c, false)
	if err != nil {
		return err
	}
	if err = s.accounts.SaveCodex(id, &identity, list); err != nil {
		return err
	}
	s.invalidate(id)
	if _, proof, ok := s.accounts.LookupCodex(id + "/" + list[0].ID); ok && proof != "" {
		s.cache(s.sessionFor(id, proof, &identity), token)
	}
	s.set(id, st)
	return nil
}

func (s *Service) RefreshModels(ctx context.Context, id string) error {
	if err := s.acquire(ctx, id); err != nil {
		return err
	}
	defer s.release(id)
	identity, err := s.accounts.QuotaIdentity(id)
	if err != nil || identity == nil {
		return errCLI
	}
	if identity.Mismatch {
		return errMismatch
	}
	s.retireWorker(id)
	home, err := s.home(id)
	if err != nil {
		return err
	}
	c, err := s.open(ctx, home)
	if err != nil {
		return err
	}
	defer c.close()
	plan, err := verifiedPlan(c, *identity)
	if err != nil {
		return s.identityFailure(id, identity, err)
	}
	list, err := models(c, home)
	if err != nil {
		return err
	}
	next := *identity
	next.Plan = plan
	if len(list) == 0 {
		s.invalidate(id)
	}
	if err = s.accounts.SaveCodex(id, &next, list); err != nil {
		return err
	}
	if st := s.State(id); st != nil {
		st.Plan = plan
		s.set(id, *st)
	}
	if len(list) == 0 {
		return errEmptyModels
	}
	return nil
}

// Email and workspace names alone cannot clear a known account ID mismatch.
// Block new sessions for this profile until readUsage verifies the binding
// or the user explicitly disconnects it. Called with the profile acquired.
func (s *Service) identityFailure(id string, identity *subscription.QuotaIdentity, err error) error {
	s.invalidate(id)
	if err != errMismatch {
		return err
	}
	s.set(id, State{Stage: "bound", Workspace: identity.Workspace, Error: err.Error()})
	if !identity.Mismatch {
		next := *identity
		next.Mismatch, next.Plan = true, ""
		if saveErr := s.accounts.BindQuota(id, &next); saveErr != nil {
			return errors.Join(err, saveErr)
		}
	}
	return err
}

func (s *Service) invalidate(id string) {
	s.mu.Lock()
	v := s.sessions[id]
	if v != nil {
		if v.expiry != nil {
			v.expiry.Stop()
		}
		v.token = ""
		v.cancel()
		delete(s.sessions, id)
	}
	s.mu.Unlock()
	if v != nil {
		v.stopWorker()
	}
}

func (s *Service) currentSession(id string) *session {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.sessions[id]
}

// Caller owns the profile throughout lookup, verification and publication.
func (s *Service) sessionFor(id, proof string, a *subscription.QuotaIdentity) *session {
	binding := loginBinding{proof, a.Email, a.Workspace, a.AccountID}
	v := s.currentSession(id)
	if v != nil {
		if v.binding == binding {
			return v
		}
		s.invalidate(id)
	}
	ctx, cancel := context.WithCancel(context.Background())
	v = &session{life: ctx, cancel: cancel, binding: binding}
	s.mu.Lock()
	s.sessions[id] = v
	s.mu.Unlock()
	return v
}

func (s *Service) cached(v *session) (proxy.CodexSession, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if v.token == "" || !time.Now().Before(v.until) {
		return proxy.CodexSession{}, false
	}
	return proxy.CodexSession{Token: v.token, AccountID: v.binding.accountID, Life: v.life}, true
}

func (s *Service) cache(v *session, token string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	v.token = token
	if v.expiry != nil {
		v.expiry.Stop()
	}
	v.until = time.Now().Add(tokenTTL)
	v.expiry = time.AfterFunc(tokenTTL, func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		if !time.Now().Before(v.until) {
			v.token = ""
		}
	})
}

func (s *Service) LookupCodex(slug string) (config.Route, string, bool) {
	return s.accounts.LookupCodex(slug)
}

func (s *Service) boundLogin(route config.Route, proof string) (*subscription.QuotaIdentity, error) {
	r, key, ok := s.accounts.LookupCodex(route.Slug)
	if !ok || proof == "" || key != proof || r.Slug != route.Slug || r.ProviderID != route.ProviderID || r.Model.ID != route.Model.ID {
		return nil, errMismatch
	}
	a, err := s.accounts.QuotaIdentity(route.ProviderID)
	if err != nil || a == nil {
		return nil, errCLI
	}
	if a.Mismatch {
		return nil, errMismatch
	}
	return a, nil
}

// Authorize verifies publication again under the same lock used to detach
// profiles. A disconnect cancels all active transports for this login.
func (s *Service) Authorize(ctx context.Context, route config.Route, proof string, force bool) (proxy.CodexSession, error) {
	var zero proxy.CodexSession
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	id := route.ProviderID
	if err := s.acquire(ctx, id); err != nil {
		return zero, err
	}
	defer s.release(id)
	a, err := s.boundLogin(route, proof)
	if err != nil {
		return zero, err
	}
	v := s.sessionFor(id, proof, a)
	if force {
		// A 401 must bypass both layers, including Codex's in-process state.
		v.stopWorker()
	} else if auth, ok := s.cached(v); ok {
		return auth, nil
	}
	plan, token, err := s.readLogin(ctx, id, v, a, true, force)
	if err != nil {
		return zero, s.identityFailure(id, a, err)
	}
	// Fill the label for a pre-0.6.1 login on first use. Learning the label
	// must not trigger extra queries or write to the account file.
	if plan != "" && a.Plan == "" {
		if st := s.State(id); st != nil && st.Plan == "" && st.Error == "" {
			st.Plan = plan
			s.set(id, *st)
		}
	}
	s.cache(v, token)
	return proxy.CodexSession{Token: token, AccountID: a.AccountID, Life: v.life}, nil
}
