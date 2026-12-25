package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"codex-go/internal/config"
)

func TestWaitWebMarkerSlowApproval(t *testing.T) {
	path := filepath.Join(t.TempDir(), instanceFile)
	old := []byte("old")
	if err := os.WriteFile(path, old, 0600); err != nil {
		t.Fatal(err)
	}
	synctest.Test(t, func(t *testing.T) {
		go func() {
			// Approval can take longer than the normal readiness deadline.
			time.Sleep(13 * time.Second)
			if err := config.WriteAtomic(path, []byte("fresh")); err != nil {
				t.Error(err)
			}
		}()
		marker, err := waitWebMarker(path, old, make(chan error))
		if err != nil || string(marker) != "fresh" {
			t.Fatalf("expected new marker after approval, got %q, %v", marker, err)
		}
	})
}

func TestWaitWebMarkerConcurrentStart(t *testing.T) {
	path := filepath.Join(t.TempDir(), instanceFile)
	if err := config.WriteAtomic(path, []byte("winner")); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	done <- nil // The duplicate child verified the winner before the first tick.
	marker, err := waitWebMarker(path, []byte("stale"), done)
	if err != nil || string(marker) != "winner" {
		t.Fatalf("expected the running instance marker, got %q, %v", marker, err)
	}
}

func TestWaitWebMarkerFailure(t *testing.T) {
	path := filepath.Join(t.TempDir(), instanceFile)
	synctest.Test(t, func(t *testing.T) {
		done := make(chan error)
		start := time.Now()
		_, err := waitWebMarker(path, nil, done)
		if err == nil || !strings.Contains(err.Error(), "钥匙串") || time.Since(start) != 2*time.Minute {
			t.Fatalf("expected Keychain timeout after two minutes, got %v after %v", err, time.Since(start))
		}
		close(done)
		start = time.Now()
		_, err = waitWebMarker(path, nil, done)
		if err == nil || !strings.Contains(err.Error(), "提前退出") || time.Since(start) != 0 {
			t.Fatalf("expected immediate child exit, got %v after %v", err, time.Since(start))
		}
	})
}
