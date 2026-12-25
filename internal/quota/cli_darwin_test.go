package quota

import (
	"os"
	"path/filepath"
	"testing"
)

func TestBundledCLI(t *testing.T) {
	t.Setenv("PATH", "/usr/bin:/bin:/usr/sbin:/sbin")
	system := t.TempDir()
	user := filepath.Join(t.TempDir(), "User Apps")
	install := func(dir, app, entry string, mode os.FileMode) string {
		t.Helper()
		path := filepath.Join(dir, app, "Contents", "Resources", entry)
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte("#!/bin/sh\nexit 0\n"), mode); err != nil {
			t.Fatal(err)
		}
		return path
	}
	check := func(want string) {
		t.Helper()
		if got := bundledCLI(system, user); got != want {
			t.Fatalf("bundled CLI = %q, want %q", got, want)
		}
	}
	const native = "codex-cli/CodexCLI.app/Contents/MacOS/codex"
	check("")
	install(system, "Codex.app", "codex-cli/bin/codex", 0600)
	check("")
	check(install(user, "ChatGPT.app", native, 0700))
	check(install(system, "ChatGPT.app", "codex-cli/bin/codex", 0700))
	check(install(system, "ChatGPT.app", native, 0700))
	check(install(system, "Codex.app", native, 0700))
	check(install(system, "Codex.app", "codex", 0700))
}
