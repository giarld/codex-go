package admin

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"codex-go/internal/config"
)

// Language belongs to the local gateway, not to a browser profile. Keep this
// preference separate from the routing config, its revision and its backups.
type Language struct {
	mu      sync.Mutex
	path    string
	current string
	changed chan struct{}
}

func newLanguage(dir string) *Language {
	l := &Language{path: filepath.Join(dir, ".ui-language"), current: "zh-CN", changed: make(chan struct{}, 1)}
	if b, err := os.ReadFile(l.path); err == nil && strings.TrimSpace(string(b)) == "en" {
		l.current = "en"
	}
	return l
}

func (l *Language) Current() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.current
}

// Changed wakes the tray to read Current. Coalesce rapid changes and never
// block the management API if this instance has no tray.
func (l *Language) Changed() <-chan struct{} { return l.changed }

func (l *Language) set(lang string) error {
	if lang != "zh-CN" && lang != "en" {
		return errors.New("不支持该界面语言")
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if lang == l.current {
		return nil
	}
	if err := config.WriteAtomic(l.path, []byte(lang+"\n")); err != nil {
		return errors.New("无法保存界面语言，请检查配置目录权限")
	}
	l.current = lang
	select {
	case l.changed <- struct{}{}:
	default:
	}
	return nil
}
