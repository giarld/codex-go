//go:build !windows

package quota

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
)

func desktopCLI() string {
	if runtime.GOOS != "darwin" {
		return ""
	}
	dirs := []string{"/Applications"}
	if home, err := os.UserHomeDir(); err == nil && filepath.IsAbs(home) {
		dirs = append(dirs, filepath.Join(home, "Applications"))
	}
	return bundledCLI(dirs...)
}

// Finder doesn't inherit shell-managed CLI paths. Prefer the native binary
// bundled with the desktop app so a separate Node installation isn't needed.
func bundledCLI(dirs ...string) string {
	for _, dir := range dirs {
		for _, app := range []string{"Codex.app", "ChatGPT.app"} {
			resources := filepath.Join(dir, app, "Contents", "Resources")
			for _, entry := range []string{
				"codex",
				"codex-cli/CodexCLI.app/Contents/MacOS/codex",
				"codex-cli/bin/codex",
			} {
				if exe, err := exec.LookPath(filepath.Join(resources, entry)); err == nil {
					return exe
				}
			}
		}
	}
	return ""
}

func hideConsole(c *exec.Cmd) {}
