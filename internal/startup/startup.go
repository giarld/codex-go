// Package startup manages one opt-in login entry for the current user.
package startup

import (
	"errors"
	"os"
	"path/filepath"
)

const LoginFlag = "--login-start"

type store interface {
	read() (string, error)
	create(string) error
	remove() error
}

type Setting struct {
	store store
	entry string
	err   error
}

// New captures only the executable and resolved homes, never the environment
// or arguments from an HTTP request. Constructing a setting does not write it.
func New(dir, native string) Setting {
	exe, err := os.Executable()
	if err != nil || !filepath.IsAbs(exe) || !filepath.IsAbs(dir) || !filepath.IsAbs(native) {
		return Setting{err: errors.New("无法确定自启动程序或配置目录的完整路径")}
	}
	return platform([]string{exe, LoginFlag, dir, native})
}

func (s Setting) Enabled() (bool, error) {
	if s.err != nil {
		return false, s.err
	}
	value, err := s.store.read()
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, errors.New("无法读取登录启动项，请检查系统权限")
	}
	if value != s.entry {
		return false, errors.New("同名启动项与当前程序或配置不一致，请先核对并移除旧启动项")
	}
	return true, nil
}

func (s Setting) Set(enable bool) error {
	// Recheck on every change: another installation may own the entry.
	current, err := s.Enabled()
	if err != nil || current == enable {
		return err
	}
	if enable {
		err = s.store.create(s.entry)
	} else {
		err = s.store.remove()
	}
	if err != nil {
		return errors.New("无法更改登录启动项，请检查系统权限后刷新重试")
	}
	return nil
}
