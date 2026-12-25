//go:build !windows

package quota

import "os/exec"

func desktopCLI() string      { return "/Applications/Codex.app/Contents/Resources/codex" }
func hideConsole(c *exec.Cmd) {}
