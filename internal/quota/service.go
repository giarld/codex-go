package quota

import (
	"context"
	"crypto/rand"
	"errors"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"codex-go/internal/config"
	"codex-go/internal/proxy"
	"codex-go/internal/subscription"
)

// State is the only data published to the local UI. Email is displayed only
// while the user is confirming a specific pending login.
type State struct {
	Stage     string
	Email     string           `json:",omitempty"`
	Workspace string           `json:",omitempty"`
	Plan      string           `json:",omitempty"`
	Challenge string           `json:",omitempty"`
	Error     string           `json:",omitempty"`
	Limits    *proxy.PlanQuota `json:",omitempty"`
}
type accounts interface {
	QuotaIdentity(string) (*subscription.QuotaIdentity, error)
	CheckQuotaEmail(string, string) error
	BindQuota(string, *subscription.QuotaIdentity) error
	SaveCodex(string, *subscription.QuotaIdentity, []config.Model) error
	LookupCodex(string) (config.Route, string, bool)
	CancelDraft(string)
}
type login struct {
	id     string
	cancel context.CancelFunc
	done   chan struct{}
}
type Service struct {
	root      string
	accounts  accounts
	open      func(context.Context, string) (client, error)
	mu        sync.Mutex // Protect local state only; never hold across CLI calls.
	busy      map[string]chan struct{}
	preparing map[string]context.CancelFunc
	closeOnce sync.Once
	states    map[string]State
	pending   *login
	closed    bool
	sessions  map[string]*session
}

func New(configPath string, manager *subscription.Manager) *Service {
	return &Service{
		root: configPath + ".quota", accounts: manager, open: launch,
		states: make(map[string]State), busy: make(map[string]chan struct{}),
		sessions: make(map[string]*session), preparing: make(map[string]context.CancelFunc),
	}
}

// One operation at a time per isolated CODEX_HOME. A waiter must re-check
// publication and identity after acquiring the profile, not before waiting.
func (s *Service) acquire(ctx context.Context, id string) error {
	for {
		s.mu.Lock()
		if s.closed {
			s.mu.Unlock()
			return errCLI
		}
		if err := ctx.Err(); err != nil {
			s.mu.Unlock()
			return err
		}
		done := s.busy[id]
		if done == nil {
			s.busy[id] = make(chan struct{})
			s.mu.Unlock()
			return nil
		}
		s.mu.Unlock()
		select {
		case <-done:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
}

func (s *Service) release(id string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	close(s.busy[id])
	delete(s.busy, id)
	delete(s.preparing, id)
}

func (s *Service) State(id string) *State {
	s.mu.Lock()
	st, ok := s.states[id]
	s.mu.Unlock()
	if ok {
		return &st
	}
	if a, _ := s.accounts.QuotaIdentity(id); a != nil {
		if a.Mismatch {
			return &State{Stage: "bound", Workspace: a.Workspace, Error: errMismatch.Error()}
		}
		return &State{Stage: "bound", Workspace: a.Workspace, Plan: a.Plan}
	}
	return nil
}

func (s *Service) set(id string, st State) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if st.Stage == "" {
		delete(s.states, id)
	} else {
		s.states[id] = st
	}
}

func (s *Service) home(id string) (string, error) {
	tag, ok := strings.CutPrefix(id, "chatgpt/")
	if !ok || tag == "" || len(tag) > 64 || strings.Trim(tag, "abcdefghijklmnopqrstuvwxyz0123456789") != "" {
		return "", errCLI
	}
	root, err := filepath.Abs(s.root)
	if err != nil {
		return "", errCLI
	}
	home := filepath.Join(root, "profile-"+tag)
	for _, dir := range []string{root, home} {
		if err := os.Mkdir(dir, 0700); err != nil && !os.IsExist(err) {
			return "", errCLI
		}
		if stat, err := os.Lstat(dir); err != nil || !stat.IsDir() || stat.Mode()&os.ModeSymlink != 0 {
			return "", errCLI
		}
	}
	return home, nil
}

func (s *Service) Start(id string) (string, error) {
	if err := s.acquire(context.Background(), id); err != nil {
		return "", err
	}
	defer s.release(id)
	a, err := s.accounts.QuotaIdentity(id)
	if err != nil {
		return "", err
	}
	if a != nil {
		return "", errors.New("此账号已登录 Codex，请先退出再重新登录")
	}
	home, err := s.home(id)
	if err != nil {
		return "", err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	// Only login needs the shared browser callback. Reserve it before launch.
	p := &login{id: id, cancel: cancel, done: make(chan struct{})}
	s.mu.Lock()
	if s.pending != nil {
		s.mu.Unlock()
		cancel()
		return "", errors.New("请先完成或取消正在进行的 Codex 登录")
	}
	s.pending = p
	s.mu.Unlock()
	startup := time.AfterFunc(15*time.Second, cancel)
	defer startup.Stop()
	c, err := s.open(ctx, home)
	if err != nil {
		close(p.done)
		s.stopLogin(id)
		return "", err
	}
	var r struct{ Type, LoginID, AuthURL string }
	if c.call("account/login/start", map[string]string{"type": "chatgpt"}, &r) != nil || r.Type != "chatgpt" || r.LoginID == "" || !validLoginURL(r.AuthURL) {
		cancel()
		c.close()
		close(p.done)
		s.stopLogin(id)
		return "", errors.New("未能启动官方 Codex 登录，请确认版本及本机回调端口可用")
	}
	s.set(id, State{Stage: "waiting"})
	go func() {
		defer close(p.done)
		defer cancel()
		defer c.close()
		err := c.wait(r.LoginID)
		var a account
		if err == nil {
			a, err = readAccount(c)
		}
		if err == nil {
			err = s.accounts.CheckQuotaEmail(id, a.Email)
		}
		if err != nil {
			if ctx.Err() == nil {
				_ = c.call("account/logout", nil, nil)
			}
			s.set(id, State{Stage: "failed", Error: err.Error()})
			return
		}
		s.set(id, State{Stage: "confirm", Email: a.Email, Workspace: a.WorkspaceName, Plan: planType(a.PlanType), Challenge: rand.Text()})
	}()
	return r.AuthURL, nil
}

func (s *Service) currentLogin() *login {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.pending
}

func (s *Service) stopLogin(id string) {
	if p := s.currentLogin(); p != nil && p.id == id {
		p.cancel()
		<-p.done
		s.mu.Lock()
		s.pending = nil
		s.mu.Unlock()
	}
}

// The browser must confirm the identity displayed for this exact attempt.
// Re-open the same isolated profile to verify both persistence and identity.
func (s *Service) Refresh(ctx context.Context, id, challenge string) error {
	if err := s.acquire(ctx, id); err != nil {
		return err
	}
	defer s.release(id)
	identity, err := s.accounts.QuotaIdentity(id)
	if err != nil {
		return err
	}
	st := s.State(id)
	if st == nil {
		return errCLI
	}
	bind := identity == nil
	if bind {
		p := s.currentLogin()
		if challenge == "" || st.Stage != "confirm" || st.Challenge != challenge || p == nil || p.id != id {
			return errors.New("请先核对并确认本次登录的账号和工作区")
		}
		select {
		case <-p.done:
		case <-ctx.Done():
			return errCLI
		}
		identity = &subscription.QuotaIdentity{Email: st.Email, Workspace: st.Workspace}
	} else if challenge != "" {
		return errMismatch
	}
	if err = s.accounts.CheckQuotaEmail(id, identity.Email); err != nil {
		return err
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
	if bind {
		if err = s.activate(c, id, home, *identity); err != nil {
			return err
		}
		s.stopLogin(id)
		return nil
	}
	u, err := readUsage(c, *identity)
	if err != nil {
		if err == errMismatch {
			return s.identityFailure(id, identity, err)
		}
		st.Error = err.Error()
		s.set(id, *st)
		return err
	}
	next := *identity
	next.AccountID, next.Plan = u.AccountID, u.plan
	next.Mismatch = false
	if next != *identity {
		if err = s.accounts.BindQuota(id, &next); err != nil {
			return err
		}
	}
	s.stopLogin(id)
	s.set(id, State{Stage: "bound", Workspace: identity.Workspace, Plan: next.Plan, Limits: u.limits()})
	return nil
}

func (s *Service) Disconnect(ctx context.Context, id string) error {
	s.cancelPreparation(id)
	if err := s.acquire(ctx, id); err != nil {
		return err
	}
	defer s.release(id)
	return s.disconnect(ctx, id)
}
func (s *Service) disconnect(ctx context.Context, id string) error {
	a, err := s.accounts.QuotaIdentity(id)
	if err != nil {
		return err
	}
	s.stopLogin(id)
	s.invalidate(id)
	st := s.State(id)
	if st == nil {
		return nil
	}
	home, err := s.home(id)
	if err != nil {
		return err
	}
	c, err := s.open(ctx, home)
	if err != nil {
		return err
	}
	defer c.close()
	if c.call("account/logout", nil, nil) != nil {
		return errors.New("无法退出此 Codex 账号，请重试")
	}
	if a != nil {
		if err = s.accounts.BindQuota(id, nil); err != nil {
			return err
		}
	}
	s.accounts.CancelDraft(id)
	s.set(id, State{})
	return nil
}

// Remove keeps account removal and logout atomic with respect to new logins.
func (s *Service) Remove(ctx context.Context, id string, remove func(context.Context, string) (bool, error)) (bool, error) {
	s.cancelPreparation(id)
	if err := s.acquire(ctx, id); err != nil {
		return false, err
	}
	defer s.release(id)
	if err := s.disconnect(ctx, id); err != nil {
		return false, err
	}
	return remove(ctx, id)
}

func (s *Service) Close() {
	s.closeOnce.Do(func() {
		s.mu.Lock()
		s.closed = true
		for _, cancel := range s.preparing {
			cancel()
		}
		active := slices.Collect(maps.Values(s.busy))
		s.mu.Unlock()
		// No new operations can enter. Drain existing ones before revoking
		// sessions so a late refresh cannot repopulate the cache on shutdown.
		for _, done := range active {
			<-done
		}
		for id := range s.sessions {
			s.invalidate(id)
		}
		if p := s.currentLogin(); p != nil {
			ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
			defer cancel()
			_ = s.disconnect(ctx, p.id)
		}
	})
}
