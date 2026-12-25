// Package secure protects local secrets with Windows DPAPI for the current user.
package secure

import (
	"encoding/base64"
	"errors"
	"golang.org/x/sys/windows"
	"unsafe"
)

func crypt(b []byte, scope string, encrypt bool) ([]byte, error) {
	if len(b) == 0 || len(scope) == 0 {
		return nil, errors.New("凭据为空")
	}
	context := []byte("codex-go/v1/" + scope)
	in := windows.DataBlob{Size: uint32(len(b)), Data: &b[0]}
	entropy := windows.DataBlob{Size: uint32(len(context)), Data: &context[0]}
	var out windows.DataBlob
	var err error
	if encrypt {
		err = windows.CryptProtectData(&in, nil, &entropy, 0, nil, windows.CRYPTPROTECT_UI_FORBIDDEN, &out)
	} else {
		err = windows.CryptUnprotectData(&in, nil, &entropy, 0, nil, windows.CRYPTPROTECT_UI_FORBIDDEN, &out)
	}
	if err != nil {
		return nil, errors.New("Windows 无法处理此凭据，请在当前用户下重新输入")
	}
	defer windows.LocalFree(windows.Handle(unsafe.Pointer(out.Data)))
	buf := unsafe.Slice(out.Data, out.Size)
	defer clear(buf)
	return append([]byte(nil), buf...), nil
}
func Seal(scope, plain string) (string, error) {
	b, err := crypt([]byte(plain), scope, true)
	return base64.StdEncoding.EncodeToString(b), err
}
func Open(scope, value string) (string, error) {
	b, err := base64.StdEncoding.DecodeString(value)
	if err != nil {
		return "", errors.New("加密凭据损坏")
	}
	plain, err := crypt(b, scope, false)
	defer clear(plain)
	return string(plain), err
}
