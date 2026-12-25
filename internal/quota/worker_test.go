package quota

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"testing/synctest"
	"time"

	"codex-go/internal/config"
	"codex-go/internal/subscription"
)

type authFixture struct {
	*fakeCLI
	opens, closes, checks, tokens, forced int
}

func (f *authFixture) close() { f.closes++ }

func (f *authFixture) call(method string, params, out any) error {
	switch method {
	case "account/read":
		f.checks++
		if f.blocked {
			<-f.ctx.Done()
			return errCLI
		}
	case "getAuthStatus":
		f.tokens++
		if params.(map[string]bool)["refreshToken"] {
			f.forced++
		}
	case "account/logout":
	default:
		panic("unexpected auth operation " + method)
	}
	return f.fakeCLI.call(method, params, out)
}

func authService(t *testing.T) (*Service, *authFixture, config.Route, string) {
	t.Helper()
	s, c := mockService(t)
	s.accounts.(*fakeAccounts).identity = &subscription.QuotaIdentity{Email: c.email, Workspace: c.workspace, AccountID: c.accountID}
	f := &authFixture{fakeCLI: c}
	open := s.open
	s.open = func(ctx context.Context, dir string) (client, error) {
		f.opens++
		_, err := open(ctx, dir)
		return f, err
	}
	r, key, _ := s.LookupCodex("chatgpt/abc123/test")
	return s, f, r, key
}

func TestAuthWorkerLifetime(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s, f, r, key := authService(t)
		s.Prewarm(t.Context(), r, "stale")
		if f.opens != 0 {
			t.Fatal("prepared a stale publication")
		}
		ctx, cancel := context.WithCancel(t.Context())
		s.Prewarm(ctx, r, key)
		cancel()
		s.Prewarm(t.Context(), r, key)
		if f.opens != 1 || f.checks != 1 || f.tokens != 0 || f.ctx.Err() != nil {
			t.Fatal("preparation must only verify one isolated login")
		}
		auth, err := s.Authorize(t.Context(), r, key, false)
		if err != nil || f.opens != 1 || f.checks != 2 || f.tokens != 1 {
			t.Fatal("did not recheck the prepared login", err)
		}
		time.Sleep(tokenTTL - time.Second)
		if _, err = s.Authorize(t.Context(), r, key, false); err != nil || f.tokens != 1 {
			t.Fatal("missed the token cache", err)
		}
		time.Sleep(time.Second)
		synctest.Wait()
		if s.sessions[r.ProviderID].token != "" {
			t.Fatal("a cache hit extended the token lifetime")
		}
		renewed, err := s.Authorize(t.Context(), r, key, false)
		if err != nil || renewed.Life != auth.Life || f.opens != 1 || f.checks != 3 || f.tokens != 2 || f.forced != 0 {
			t.Fatal("expiry did not reverify using the same worker", err)
		}
		time.Sleep(workerTTL - tokenTTL)
		synctest.Wait()
		if f.closes != 1 || f.ctx.Err() == nil || auth.Life.Err() != nil {
			t.Fatal("retirement must release the process but preserve the live connection")
		}
		if _, err = s.Authorize(t.Context(), r, key, false); err != nil || f.opens != 2 {
			t.Fatal("failed to restart the worker", err)
		}
		s.Close()
		if f.closes != 2 || auth.Life.Err() == nil {
			t.Fatal("worker or login survived shutdown")
		}
	})
}

func TestAuthWorkerRevocation(t *testing.T) {
	s, f, r, key := authService(t)
	auth, err := s.Authorize(t.Context(), r, key, false)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.Authorize(t.Context(), r, key, true); err != nil || f.opens != 2 || f.checks != 2 || f.forced != 1 || f.closes != 1 {
		t.Fatal("401 reused a cached login", err)
	}
	if err = s.Disconnect(t.Context(), r.ProviderID); err != nil || auth.Life.Err() == nil || f.closes != 3 || f.logout != 1 {
		t.Fatal("logout failed to retire the worker and revoke all transports", err)
	}
	s.Prewarm(t.Context(), r, key)
	if f.opens != 3 {
		t.Fatal("reopened a detached login")
	}
}

func TestAuthWorkerBinding(t *testing.T) {
	s, f, r, key := authService(t)
	first, err := s.Authorize(t.Context(), r, key, false)
	if err != nil {
		t.Fatal(err)
	}
	a := s.accounts.(*fakeAccounts)
	a.identity.AccountID = "replacement"
	second, err := s.Authorize(t.Context(), r, key, false)
	if err != nil || first.Life.Err() == nil || f.opens != 2 || f.tokens != 2 || second.AccountID != "replacement" {
		t.Fatal("reused credentials across different bindings", err)
	}
	f.workspace = "Other"
	if _, err = s.Authorize(t.Context(), r, key, true); !errors.Is(err, errMismatch) || second.Life.Err() == nil || !a.identity.Mismatch || f.tokens != 2 || f.opens != f.closes {
		t.Fatal("workspace mismatch did not revoke or block the login", err)
	}
	s.Prewarm(t.Context(), r, key)
	if f.opens != 3 {
		t.Fatal("prepared a blocked login")
	}
}

type publishedProfiles struct {
	twoProfiles
	proof string
}

func (p *publishedProfiles) LookupCodex(slug string) (config.Route, string, bool) {
	if slug == "chatgpt/other/test" {
		return config.Route{ProviderID: "chatgpt/other", Slug: slug, Model: config.Model{ID: "test"}}, p.proof, true
	}
	return p.fakeAccounts.LookupCodex(slug)
}

func TestAuthWorkerProfileIsolation(t *testing.T) {
	s, first, a, proof := authService(t)
	accounts := &publishedProfiles{twoProfiles{s.accounts.(*fakeAccounts)}, "second"}
	s.accounts = accounts
	second := &authFixture{fakeCLI: &fakeCLI{email: "b@example.test"}}
	open := s.open
	s.open = func(ctx context.Context, dir string) (client, error) {
		if dir == filepath.Join(s.root, "profile-other") {
			second.opens++
			second.ctx = ctx
			return second, nil
		}
		return open(ctx, dir)
	}
	b, key, _ := s.LookupCodex("chatgpt/other/test")
	s.Prewarm(t.Context(), a, proof)
	s.Prewarm(t.Context(), b, key)
	one, err := s.Authorize(t.Context(), a, proof, false)
	if err != nil {
		t.Fatal(err)
	}
	two, err := s.Authorize(t.Context(), b, key, false)
	if err != nil || first.opens != 1 || second.opens != 1 || first.tokens != 1 || second.tokens != 1 || one.Life == two.Life {
		t.Fatal("shared workers or cache across profiles", err)
	}
	accounts.proof = "new"
	if _, err = s.Authorize(t.Context(), b, key, false); !errors.Is(err, errMismatch) {
		t.Fatal("accepted stale proof on a cache hit")
	}
	if _, err = s.Authorize(t.Context(), b, accounts.proof, false); err != nil || two.Life.Err() == nil || one.Life.Err() != nil || first.closes != 0 || second.closes != 1 || second.tokens != 2 {
		t.Fatal("rotated proof failed to replace only its own worker and session", err)
	}
}

func TestAuthWorkerCancellation(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s, f, r, key := authService(t)
		s.Prewarm(t.Context(), r, key)
		f.blocked = true
		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		defer cancel()
		_, err := s.Authorize(ctx, r, key, false)
		if !errors.Is(err, context.DeadlineExceeded) || f.closes != 1 || f.tokens != 0 {
			t.Fatal("timed-out RPC retained the process", err)
		}
		go s.Prewarm(t.Context(), r, key)
		synctest.Wait()
		start := time.Now()
		s.Close()
		if f.opens != 2 || f.closes != 2 || time.Since(start) != 0 {
			t.Fatal("shutdown waited on speculative verification")
		}
	})
}

func TestAuthWorkerConcurrentStart(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s, f, r, key := authService(t)
		open := s.open
		ready := make(chan struct{})
		s.open = func(ctx context.Context, home string) (client, error) {
			<-ready
			return open(ctx, home)
		}
		go s.Prewarm(t.Context(), r, key)
		synctest.Wait()
		for range 8 {
			go func() {
				if _, err := s.Authorize(t.Context(), r, key, false); err != nil {
					t.Error(err)
				}
			}()
		}
		synctest.Wait()
		close(ready)
		synctest.Wait()
		if f.opens != 1 || f.checks != 2 || f.tokens != 1 {
			t.Fatal("concurrent first users did not share verification and token acquisition")
		}
	})
}

func TestDisconnectInterruptsPrewarm(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s, f, r, key := authService(t)
		f.blocked = true
		go s.Prewarm(t.Context(), r, key)
		synctest.Wait()
		start := time.Now()
		err := s.Disconnect(t.Context(), r.ProviderID)
		if err != nil || time.Since(start) != 0 || f.opens != 2 || f.closes != 2 || f.logout != 1 || f.tokens != 0 {
			t.Fatal("logout waited for or leaked a speculative worker", err)
		}
	})
}

// The first subprocess exits after account/read. Only that read can be
// retried on a new isolated process, before requesting any token.
func TestAuthWorkerDeadPipe(t *testing.T) {
	if os.Getenv("CODEX_GO_TEST_AUTH_PIPE") == "1" {
		in := bufio.NewScanner(os.Stdin)
		if in.Scan() {
			fmt.Println(`{"id":1,"result":{}}`)
		}
		if in.Scan() && in.Scan() {
			fmt.Println(`{"id":2,"result":{"account":{"type":"chatgpt","email":"a@example.test","workspaceName":"Team"}}}`)
		}
		return
	}
	s, f, r, key := authService(t)
	open := s.open
	s.open = func(ctx context.Context, home string) (client, error) {
		s.open = open
		cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestAuthWorkerDeadPipe$")
		cmd.Env = append(os.Environ(), "CODEX_GO_TEST_AUTH_PIPE=1")
		return connectCLI(cmd, false)
	}
	s.Prewarm(t.Context(), r, key)
	if v := s.sessions[r.ProviderID]; v == nil || v.worker == nil {
		t.Fatal("subprocess did not complete account verification")
	}
	if _, err := s.Authorize(t.Context(), r, key, false); err != nil || f.opens != 1 || f.tokens != 1 {
		t.Fatal("failed to replace a dead worker", err)
	}
}
