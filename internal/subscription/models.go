package subscription

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"time"

	"codex-go/internal/config"
)

var modelID = regexp.MustCompile("^[a-zA-Z0-9][a-zA-Z0-9_.:-]{0,254}$")
var errNoModels = errors.New("未返回可列出的订阅模型，请核对计划和工作区权限")

func (m *Manager) models(ctx context.Context, access string) ([]config.Model, error) {
	status, data, err := m.request(ctx, resource+"/models", nil, access)
	if err != nil {
		return nil, err
	}
	if status == 401 {
		return nil, errLogin
	}
	if status == 403 {
		return nil, errors.New("当前账号或工作区不允许使用订阅模型")
	}
	var response struct {
		Models []struct {
			Slug       string                    `json:"slug"`
			Name       string                    `json:"display_name"`
			Visibility string                    `json:"visibility"`
			Window     int64                     `json:"context_window"`
			Default    string                    `json:"default_reasoning_level"`
			Modes      []struct{ Effort string } `json:"supported_reasoning_levels"`
			Summary    bool                      `json:"supports_reasoning_summary_parameter"`
			Inputs     []string                  `json:"input_modalities"`
		} `json:"models"`
	}
	if status != 200 || json.Unmarshal(data, &response) != nil || response.Models == nil {
		return nil, errors.New("无法获取订阅模型，请稍后刷新模型")
	}
	var models []config.Model
	var malformed bool
	seen := map[string]bool{}
	for _, item := range response.Models {
		if item.Visibility == "" || item.Visibility == "list" && !modelID.MatchString(item.Slug) {
			malformed = true
			continue
		}
		if item.Visibility != "list" || seen[item.Slug] {
			continue
		}
		seen[item.Slug] = true
		x := config.Model{ID: item.Slug, DisplayName: item.Name, Priority: int32(len(models)), Enabled: true, Window: item.Window, Summary: item.Summary, Image: slices.Contains(item.Inputs, "image")}
		if x.DisplayName == "" {
			x.DisplayName = x.ID
		}
		for _, l := range item.Modes {
			if config.ValidEffort(l.Effort) && !slices.Contains(x.Efforts, l.Effort) {
				x.Efforts = append(x.Efforts, l.Effort)
			}
		}
		if slices.Contains(x.Efforts, item.Default) {
			x.Default = item.Default
		} else if len(x.Efforts) > 0 {
			x.Default = x.Efforts[0]
		}
		models = append(models, x)
	}
	if len(models) == 0 {
		if malformed {
			return nil, errors.New("订阅模型列表格式异常，请稍后刷新模型")
		}
		return nil, errNoModels
	}
	return models, nil
}

// Serialize renewal, re-read after acquiring the lock, and publish the
// replacement refresh token before starting a request with the new grant.
func (m *Manager) access(ctx context.Context, id string) (account, error) {
	v := m.data.Load()
	a, err := v.get(id)
	if err != nil {
		return a, err
	}
	if !v.unsaved[id] && a.Access != "" && time.Until(a.Expiry) > time.Minute {
		return a, nil
	}
	m.edit.Lock()
	defer m.edit.Unlock()
	v = m.data.Load()
	if m.closed {
		return account{}, errStorage
	}
	if v.unsaved[id] {
		if err := m.save(*v); err != nil {
			return account{}, err
		}
	}
	a, err = v.get(id)
	if err != nil {
		return a, err
	}
	if a.Refresh == "" {
		if a.Access != "" {
			if !a.expiredSession(time.Now()) {
				return a, nil
			}
			a.clearGrant(errLogin)
			if err := m.saveGrant(a); err != nil {
				return a, err
			}
		}
		if a.NeedsConsent {
			return a, errPermission
		}
		return a, errLogin
	}
	if time.Until(a.Expiry) > time.Minute && a.Access != "" {
		return a, nil
	}
	if ctx.Err() != nil {
		return a, errNetwork
	}
	// A disconnected downstream must not lose a rotated refresh token.
	t, err := m.token(context.WithoutCancel(ctx), url.Values{"grant_type": {"refresh_token"}, "client_id": {a.Client}, "refresh_token": {a.Refresh}, "resource": {resource}})
	if errors.Is(err, errLogin) {
		a.clearGrant(errLogin)
	} else if err != nil {
		return a, err
	} else if t.Scope != "" && !slices.Contains(strings.Fields(t.Scope), planScope) {
		a.clearGrant(errPermission)
		err = errPermission
	} else {
		a.update(t)
	}
	if e := m.saveGrant(a); e != nil {
		return a, e
	}
	return a, err
}
func (m *Manager) RefreshModels(ctx context.Context, id string) error {
	a, err := m.access(ctx, id)
	if err != nil {
		return err
	}
	models, fetchErr := m.models(ctx, a.Access)
	if fetchErr != nil && !errors.Is(fetchErr, errNoModels) {
		if errors.Is(fetchErr, errLogin) {
			m.expire(a)
		}
		return fetchErr
	}
	m.edit.Lock()
	defer m.edit.Unlock()
	current, err := m.data.Load().get(id)
	if err != nil || current.Access != a.Access {
		return errors.New("账号授权已变化，请再次刷新")
	}
	current.Models, current.Issue = models, ""
	if fetchErr != nil {
		current.Issue = fetchErr.Error()
	}
	if err := m.saveGrant(current); err != nil {
		return err
	}
	return fetchErr
}
func (m *Manager) expire(a account) {
	m.edit.Lock()
	defer m.edit.Unlock()
	curr, err := m.data.Load().get(a.ID)
	if err == nil && curr.Access == a.Access {
		curr.Expiry = time.Time{}
		_ = m.saveGrant(curr)
	}
}

// PrepareResponse authenticates and builds the request before inference
// accounting starts. The single-use sender keeps credentials inside Manager.
func (m *Manager) PrepareResponse(ctx context.Context, route config.Route, body io.Reader, size int64) (func() (*http.Response, error), error) {
	a, err := m.access(ctx, route.ProviderID)
	if err != nil {
		return nil, err
	}
	if !slices.ContainsFunc(a.Models, func(x config.Model) bool { return x.ID == route.Model.ID && a.ID+"/"+x.ID == route.Slug }) {
		return nil, errMissing
	}
	r, err := http.NewRequestWithContext(ctx, http.MethodPost, resource+"/responses", body)
	if err != nil || ctx.Err() != nil {
		return nil, errNetwork
	}
	r.ContentLength = size
	r.GetBody = nil
	r.Header.Set("Authorization", "Bearer "+a.Access)
	r.Header.Set("User-Agent", "codex-go")
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("Accept", "text/event-stream")
	return func() (*http.Response, error) {
		res, err := m.http.Do(r)
		if err != nil {
			return nil, errNetwork
		}
		if res.StatusCode == http.StatusUnauthorized {
			m.expire(a)
		}
		return res, nil
	}, nil
}
