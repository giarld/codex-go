package subscription

import (
	"crypto/rand"
	"errors"
	"strings"
	"time"

	"codex-go/internal/config"
)

// QuotaIdentity is private metadata for the selected Codex workspace. The
// independent credentials themselves are managed exclusively by Codex.
type QuotaIdentity struct {
	Email, Workspace, AccountID string
	Plan                        string `json:",omitempty"`
	Mismatch                    bool   `json:",omitempty"`
}

// A draft is visible only to the admin session until the user confirms
// the account returned by the independent Codex login.
func (m *Manager) Draft(name string) (string, error) {
	m.edit.Lock()
	defer m.edit.Unlock()
	if m.issue != "" {
		return "", errStorage
	}
	if m.draft.Load() != nil {
		return "", errors.New("请先完成或取消正在进行的登录")
	}
	if err := m.claim(); err != nil {
		return "", err
	}
	name = strings.TrimSpace(name)
	if err := m.data.Load().validName("", name); err != nil {
		return "", err
	}
	id := config.PlanPrefix + strings.ToLower(rand.Text()[:16])
	m.draft.Store(&account{View: View{ID: id, Name: name, Draft: true}})
	return id, nil
}

func (m *Manager) CancelDraft(id string) {
	if a := m.draft.Load(); a != nil && a.ID == id {
		m.draft.CompareAndSwap(a, nil)
	}
}

func (m *Manager) codexAccount(id string) (account, error) {
	if a, err := m.data.Load().get(id); err == nil {
		return a, nil
	}
	if a := m.draft.Load(); a != nil && a.ID == id {
		return *a, nil
	}
	return account{}, errMissing
}

func (m *Manager) LookupCodex(slug string) (config.Route, string, bool) {
	route, proof, ok := m.Lookup(slug)
	if !ok || proof == "" {
		return config.Route{}, "", false
	}
	a, err := m.data.Load().get(route.ProviderID)
	return route, proof, err == nil && a.QuotaIdentity != nil && !a.QuotaIdentity.Mismatch && a.Proof == proof
}

func (m *Manager) QuotaIdentity(id string) (*QuotaIdentity, error) {
	if err := m.retryClaim(); err != nil {
		return nil, err
	}
	a, err := m.codexAccount(id)
	if err != nil {
		return nil, err
	}
	return a.QuotaIdentity, nil
}

// Existing installations retained only a hint. An explicit confirmation of
// the full Codex identity and workspace is required even after this check.
func (m *Manager) CheckQuotaEmail(id, email string) error {
	a, err := m.codexAccount(id)
	if err != nil {
		return err
	}
	user, domain, ok := strings.Cut(email, "@")
	if !ok || user == "" || domain == "" || len(email) > 256 {
		return errors.New("Codex 未返回可供核对的邮箱，请更换登录账号")
	}
	if a.VerifiedEmail != "" && !strings.EqualFold(a.VerifiedEmail, email) || a.Hint != "" && !strings.EqualFold(a.Hint, string([]rune(user)[:1])+"***@"+domain) {
		return errors.New("Codex 登录邮箱与关联订阅不符，请选择相同账号")
	}
	return nil
}

func (m *Manager) BindQuota(id string, identity *QuotaIdentity) error {
	return m.SaveCodex(id, identity, nil)
}

func (m *Manager) SaveCodex(id string, identity *QuotaIdentity, models []config.Model) error {
	m.edit.Lock()
	defer m.edit.Unlock()
	a, err := m.codexAccount(id)
	if err != nil {
		return err
	}
	if identity != nil {
		if err = m.CheckQuotaEmail(id, identity.Email); err != nil {
			return err
		}
		for _, other := range m.data.Load().Accounts {
			prev := other.QuotaIdentity
			if prev != nil && other.ID != id && strings.EqualFold(prev.Email, identity.Email) && (prev.AccountID != "" && prev.AccountID == identity.AccountID || (prev.AccountID == "" || identity.AccountID == "") && prev.Workspace == identity.Workspace) {
				return errors.New("此 Codex 账号和工作区已关联，请勿重复添加")
			}
		}
	}
	if identity != nil {
		if err := m.data.Load().validName(id, a.Name); err != nil {
			return err
		}
		if a.QuotaIdentity == nil || a.Proof == "" {
			a.Proof = rand.Text() + rand.Text()
		}
		a.Draft = false
		a.VerifiedEmail = identity.Email
		local, domain, _ := strings.Cut(identity.Email, "@")
		a.Hint = string([]rune(local)[:1]) + "***@" + domain
		if models != nil {
			a.Models = models
		}
		a.Codex = true
		a.Issue = ""
		// A usage refresh only updates the binding metadata. Retire legacy
		// credentials on login or model refresh, never on a plan change alone.
		if a.QuotaIdentity == nil || models != nil {
			a.Client, a.Subject, a.Access, a.Refresh = "", "", "", ""
			a.Expiry = time.Time{}
			a.NeedsConsent = false
		}
	} else {
		a.Codex = false
		a.Issue = "请登录 Codex"
		a.Models = nil
	}
	// A revoked binding or model list must take effect in memory even if
	// storage is temporarily unavailable. Never publish an unsaved draft.
	withdraw := a.QuotaIdentity != nil && identity != nil && (identity.Mismatch || models != nil && len(models) == 0)
	a.QuotaIdentity = identity
	if withdraw {
		return m.saveGrant(a)
	}
	v := m.data.Load().withAccount(a)
	if v.Host == "" {
		v.Host = hostID()
	}
	if err = m.save(v); err != nil {
		return err
	}
	m.CancelDraft(id)
	return nil
}
