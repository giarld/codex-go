package startup

import (
	"errors"
	"os"
	"path/filepath"
)

func platform(args []string) Setting {
	home, err := os.UserHomeDir()
	if err != nil || !filepath.IsAbs(home) {
		return Setting{err: errors.New("无法确定当前用户的登录启动项目录")}
	}
	// Finder and the CLI symlink inside the app must identify the same helper.
	args[0], err = filepath.EvalSymlinks(args[0])
	if err != nil {
		return Setting{err: errors.New("无法确定应用程序的实际路径")}
	}
	return launchAgent(home, args)
}
