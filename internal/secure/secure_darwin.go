//go:build cgo

// Package secure protects local secrets with a per-user macOS Keychain key.
package secure

import (
	"crypto/aes"
	"crypto/cipher"
	"encoding/base64"
	"errors"
	"strings"
	"sync"
)

const prefix = "macos-v1:"

var local struct {
	sync.Mutex
	aead cipher.AEAD
}

// Cache successes only. A user can unlock their keychain and retry.
func protector(create bool) (cipher.AEAD, error) {
	local.Lock()
	defer local.Unlock()
	if local.aead != nil {
		return local.aead, nil
	}
	key, err := keychainKey(create)
	if err != nil {
		return nil, err
	}
	defer clear(key)
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	local.aead, err = cipher.NewGCMWithRandomNonce(block)
	return local.aead, err
}

func Seal(scope, plain string) (string, error) {
	if scope == "" || plain == "" {
		return "", errors.New("凭据为空")
	}
	aead, err := protector(true)
	if err != nil {
		return "", err
	}
	b := aead.Seal(nil, nil, []byte(plain), []byte(prefix+scope))
	return prefix + base64.StdEncoding.EncodeToString(b), nil
}

func Open(scope, value string) (string, error) {
	encoded, ok := strings.CutPrefix(value, prefix)
	if !ok || scope == "" {
		return "", errors.New("无法识别本机加密凭据")
	}
	b, err := base64.StdEncoding.Strict().DecodeString(encoded)
	if err != nil || len(b) == 0 {
		return "", errors.New("加密凭据损坏")
	}
	aead, err := protector(false)
	if err != nil {
		return "", err
	}
	plain, err := aead.Open(nil, nil, b, []byte(prefix+scope))
	if err != nil {
		return "", errors.New("加密凭据或绑定的地址不匹配，请重新输入")
	}
	defer clear(plain)
	return string(plain), nil
}
