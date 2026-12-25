package quota

import (
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
)

func desktopCLI() string {
	parent, err := registry.OpenKey(registry.CURRENT_USER, `Software\Classes\Local Settings\Software\Microsoft\Windows\CurrentVersion\AppModel\Repository\Packages`, registry.ENUMERATE_SUB_KEYS)
	if err != nil {
		return ""
	}
	defer parent.Close()
	names, _ := parent.ReadSubKeyNames(-1)
	for _, n := range names {
		if !strings.HasPrefix(n, "OpenAI.Codex_") || !strings.HasSuffix(n, "__2p2nqsd0c76g0") {
			continue
		}
		pkg, err := registry.OpenKey(parent, n, registry.QUERY_VALUE)
		if err != nil {
			continue
		}
		root, _, err := pkg.GetStringValue("PackageRootFolder")
		pkg.Close()
		if err == nil && filepath.IsAbs(root) {
			return filepath.Join(root, "app", "resources", "codex.exe")
		}
	}
	return ""
}
func hideConsole(c *exec.Cmd) {
	c.SysProcAttr = &syscall.SysProcAttr{CreationFlags: windows.CREATE_NO_WINDOW}
}
