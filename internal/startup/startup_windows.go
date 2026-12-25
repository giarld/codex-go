package startup

import (
	"errors"
	"unicode/utf16"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
)

const runKey = `Software\Microsoft\Windows\CurrentVersion\Run`
const valueName = "codex-go"

type runEntry struct{}

func platform(args []string) Setting {
	line := windows.ComposeCommandLine(args)
	if len(utf16.Encode([]rune(line))) > 260 {
		return Setting{err: errors.New("启动命令超过 Windows 的 260 字符限制，请缩短程序或配置目录路径")}
	}
	return Setting{store: runEntry{}, entry: line}
}

func (runEntry) read() (string, error) {
	key, err := registry.OpenKey(registry.CURRENT_USER, runKey, registry.QUERY_VALUE)
	if err != nil {
		return "", err
	}
	defer key.Close()
	value, kind, err := key.GetStringValue(valueName)
	if err == nil && kind != registry.SZ {
		return "", registry.ErrUnexpectedType
	}
	return value, err
}

func (runEntry) create(line string) error {
	key, _, err := registry.CreateKey(registry.CURRENT_USER, runKey, registry.SET_VALUE)
	if err != nil {
		return err
	}
	defer key.Close()
	return key.SetStringValue(valueName, line)
}

func (runEntry) remove() error {
	key, err := registry.OpenKey(registry.CURRENT_USER, runKey, registry.SET_VALUE)
	if err != nil {
		return err
	}
	defer key.Close()
	return key.DeleteValue(valueName)
}
