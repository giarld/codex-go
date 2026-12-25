package quota

import (
	"context"
	"time"

	"codex-go/internal/config"
	"codex-go/internal/subscription"
)

// A worker serves one login only. Even continuous traffic cannot keep the
// same view of the system credential store resident indefinitely.
const workerTTL = 5 * time.Minute

type authWorker struct {
	client
	cancel context.CancelFunc
	until  time.Time
	expiry *time.Timer
}

// Explicit management reads must observe the system keyring afresh and
// never run two app-servers against the same profile.
func (s *Service) retireWorker(id string) {
	if v := s.currentSession(id); v != nil {
		v.stopWorker()
	}
}

// Worker state is accessed only by the owner of the profile, including
// timer callbacks. Never hold the service mutex while waiting for a process.
func (v *session) stopWorker() {
	w := v.worker
	if w == nil {
		return
	}
	v.worker = nil
	w.expiry.Stop()
	w.close()
	w.cancel()
}

func (s *Service) startWorker(ctx context.Context, id, home string, v *session) (*authWorker, error) {
	life, cancel := context.WithCancel(v.life)
	stop := context.AfterFunc(ctx, cancel)
	c, err := s.open(life, home)
	stop()
	if err != nil {
		cancel()
		return nil, err
	}
	if err = ctx.Err(); err != nil {
		cancel()
		c.close()
		return nil, err
	}
	w := &authWorker{client: c, cancel: cancel, until: time.Now().Add(workerTTL)}
	v.worker = w
	w.expiry = time.AfterFunc(workerTTL, func() {
		if s.acquire(v.life, id) != nil {
			return
		}
		defer s.release(id)
		if v.worker == w {
			v.stopWorker()
		}
	})
	return w, nil
}

func (s *Service) cancelPreparation(id string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if cancel := s.preparing[id]; cancel != nil {
		cancel()
	}
}

// Prewarm only the isolated app-server and account/read. Never request a
// token, refresh credentials, query usage or generate a response here.
func (s *Service) Prewarm(ctx context.Context, route config.Route, proof string) {
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	id := route.ProviderID
	// Speculative work never queues behind a real operation. A disconnect
	// or shutdown can interrupt it without waiting out the RPC timeout.
	s.mu.Lock()
	if s.closed || s.busy[id] != nil || ctx.Err() != nil {
		s.mu.Unlock()
		return
	}
	s.busy[id] = make(chan struct{})
	s.preparing[id] = cancel
	s.mu.Unlock()
	defer s.release(id)
	a, err := s.boundLogin(route, proof)
	if err != nil {
		return
	}
	v := s.sessionFor(id, proof, a)
	if _, ok := s.cached(v); ok || v.worker != nil {
		return
	}
	if _, _, err = s.readLogin(ctx, id, v, a, false, false); err == errMismatch {
		_ = s.identityFailure(id, a, err)
	}
}

// The process belongs to the login, not the initiating HTTP request. While
// stdout is blocking, request cancellation must still interrupt the RPC.
func (s *Service) readLogin(ctx context.Context, id string, v *session, a *subscription.QuotaIdentity, tokenNeeded, force bool) (string, string, error) {
	home, err := s.home(id)
	if err != nil {
		return "", "", err
	}
	if v.worker != nil && !time.Now().Before(v.worker.until) {
		v.stopWorker()
	}
	for {
		if err := ctx.Err(); err != nil {
			return "", "", err
		}
		w := v.worker
		reused := w != nil
		if !reused {
			w, err = s.startWorker(ctx, id, home, v)
			if err != nil {
				return "", "", err
			}
		}
		stop := context.AfterFunc(ctx, w.cancel)
		plan, err := verifiedPlan(w, *a)
		var token string
		if err == nil && tokenNeeded {
			token, err = inferenceToken(w, force)
		}
		stop()
		if ctx.Err() != nil && err != errMismatch {
			err = ctx.Err()
		}
		if err == nil {
			return plan, token, nil
		}
		v.stopWorker()
		// Only a dead pipe on the initial read of a retained worker is
		// recoverable. Never retry a mismatch or a token request.
		if c, ok := w.client.(*rpc); !reused || !ok || !c.broken || err != errCLI {
			return "", "", err
		}
	}
}
