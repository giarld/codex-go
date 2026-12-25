//go:build !windows && !darwin

package startup

import "errors"

func platform([]string) Setting {
	return Setting{err: errors.New("当前系统不支持跟随系统启动")}
}
