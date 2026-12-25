package main

import (
	"context"
	"crypto/rand"
	"errors"
	"io"
	"net"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"codex-go/internal/config"
)

func TestReopenBrowserTimeout(t *testing.T) {
	addr, marker := "127.0.0.1:10101", "synthetic-"+rand.Text()
	ln, err := listenReopen(addr, marker)
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	var calls atomic.Int32
	go serveReopen(ln, func() error {
		if calls.Add(1) == 1 {
			err := runBrowser("/bin/sleep", "5", 100*time.Millisecond)
			if !errors.Is(err, context.DeadlineExceeded) {
				t.Errorf("expected browser timeout, got %v", err)
			}
			return err
		}
		return nil
	})
	if handled, err := requestReopen(addr, marker); !handled || err == nil {
		t.Fatal("expected a failed first open without fallback")
	}
	if handled, err := requestReopen(addr, marker); !handled || err != nil {
		t.Fatalf("listener did not recover after timeout: %v", err)
	}
}

func TestCleanupStaleReopen(t *testing.T) {
	addr, marker := "127.0.0.1:10101", "synthetic-"+rand.Text()
	path := reopenPath(addr, marker)
	ln, err := listenReopen(addr, marker)
	if err != nil {
		t.Fatal(err)
	}
	defer os.Remove(path)
	defer ln.Close()
	cleanupStaleReopen(addr, marker)
	if _, err := os.Stat(path); err != nil {
		t.Fatal("removed a live socket", err)
	}
	ln.SetUnlinkOnClose(false) // simulate a killed gateway
	ln.Close()
	cleanupStaleReopen(addr, "different-"+marker)
	if _, err := os.Stat(path); err != nil {
		t.Fatal("removed another instance's socket", err)
	}
	cleanupStaleReopen(addr, marker)
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatal("stale socket left behind", err)
	}
	if err := os.WriteFile(path, []byte("not a socket"), 0600); err != nil {
		t.Fatal(err)
	}
	cleanupStaleReopen(addr, marker)
	if _, err := os.Stat(path); err != nil {
		t.Fatal("removed a regular file", err)
	}
}

func TestReopenDuringStartup(t *testing.T) {
	for _, previous := range []string{"", "stale"} {
		t.Run("previous="+previous, func(t *testing.T) {
			dir := t.TempDir()
			path := filepath.Join(dir, instanceFile)
			if previous != "" {
				if err := config.WriteAtomic(path, []byte(previous)); err != nil {
					t.Fatal(err)
				}
			}
			// Simulate the login gateway owning the port during Keychain approval.
			unlock, err := lockWebStartup(dir)
			if err != nil {
				t.Fatal(err)
			}
			defer unlock()
			tcp, err := net.Listen("tcp4", "127.0.0.1:0")
			if err != nil {
				t.Fatal(err)
			}
			defer tcp.Close()
			addr := tcp.Addr().String()
			result := make(chan error, 1)
			go func() { result <- manageWeb(dir, addr, "web", output{}) }()
			select {
			case err := <-result:
				t.Fatalf("did not wait for startup: %v", err)
			case <-time.After(100 * time.Millisecond):
			}
			marker := "synthetic-" + rand.Text()
			ln, err := listenReopen(addr, marker)
			if err != nil {
				t.Fatal(err)
			}
			defer ln.Close()
			var opens atomic.Int32
			go serveReopen(ln, func() error { opens.Add(1); return nil })
			if err := config.WriteAtomic(path, []byte(marker)); err != nil {
				t.Fatal(err)
			}
			unlock()
			select {
			case err := <-result:
				if err != nil || opens.Load() != 1 {
					t.Fatalf("expected a single reopen after startup, got %d: %v", opens.Load(), err)
				}
			case <-time.After(3 * time.Second):
				t.Fatal("reopen blocked after startup")
			}
		})
	}
}

func TestDesktopReopen(t *testing.T) {
	// This marker is intentionally not decryptable. An attempt to read a
	// Web key in this process would fail without touching the login Keychain.
	marker := "synthetic-" + rand.Text()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, instanceFile), []byte(marker), 0600); err != nil {
		t.Fatal(err)
	}
	httpListener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer httpListener.Close()
	addr := httpListener.Addr().String()
	ln, err := listenReopen(addr, marker)
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	path := reopenPath(addr, marker)
	if st, err := os.Stat(path); err != nil || st.Mode().Perm() != 0600 {
		t.Fatalf("expected a private socket: %v", err)
	}
	var opens atomic.Int32
	go serveReopen(ln, func() error {
		if opens.Add(1) == 3 {
			return errors.New("browser unavailable")
		}
		return nil
	})
	for _, cmd := range []string{"web", ""} {
		if err := manageWeb(dir, addr, cmd, output{}); err != nil {
			t.Fatal(err)
		}
	}
	if handled, err := requestReopen(addr, marker); !handled || err == nil {
		t.Fatal("browser failure should not retry with the Keychain")
	}
	if handled, err := requestReopen(addr, marker+"-stale"); handled || err != nil {
		t.Fatal("another marker matched the active listener")
	}
	for _, action := range []string{"web --no-open", "stop", "restart"} {
		if manageWeb(dir, addr, action, output{}) == nil {
			t.Fatalf("%s accepted a non-decryptable marker", action)
		}
	}
	if manageWeb(dir, addr, "web", output{json: true}) == nil {
		t.Fatal("returned a management link without instance authentication")
	}
	conn, err := net.DialTimeout("unix", path, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	conn.SetDeadline(time.Now().Add(time.Second))
	if _, err := io.WriteString(conn, "stop"); err != nil {
		t.Fatal(err)
	}
	if data, err := io.ReadAll(conn); err != nil || len(data) != 0 {
		t.Fatal("unexpected reply to unsupported action")
	}
	if opens.Load() != 3 {
		t.Fatalf("unexpected browser invocations: %d", opens.Load())
	}
	ln.Close()
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatal("socket left behind after shutdown")
	}
}
