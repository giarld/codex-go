//go:build !windows && (!darwin || !cgo)

package secure

import "errors"

var unsupported = errors.New("本机加密存储支持 Windows 和 macOS，macOS 请启用 CGO 重新编译")

func Seal(scope, plain string) (string, error) { return "", unsupported }
func Open(scope, value string) (string, error) { return "", unsupported }
