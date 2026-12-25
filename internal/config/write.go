package config

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"os"
	"path/filepath"

	"codex-go/internal/secure"
)

func Revision(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

func WriteAtomic(path string, b []byte) error {
	return WriteAtomicFunc(path, func(w io.Writer) error {
		_, err := w.Write(b)
		return err
	})
}

// WriteAtomicFunc streams into a private temporary file. Publish only after
// the writer, sync and close all succeed.
func WriteAtomicFunc(path string, write func(io.Writer) error) error {
	f, err := os.CreateTemp(filepath.Dir(path), ".codex-go-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	err = write(f)
	if err == nil {
		err = f.Sync()
	}
	closeErr := f.Close()
	if err != nil {
		return err
	}
	if closeErr != nil {
		return closeErr
	}
	return os.Rename(f.Name(), path)
}

func (p Provider) scope(id string) string { return "provider/" + id + "/" + p.BaseURL }
func (p *Provider) ProtectKey(id, key string) error {
	if !validSecret(key) {
		return errors.New("API Key 不能为空或包含空格及控制字符")
	}
	value, err := secure.Seal(p.scope(id), key)
	if err != nil {
		return err
	}
	p.Protected = value
	p.KeyEnv = ""
	return nil
}
func (p Provider) Key(id string) (string, error) {
	var key string
	if p.Protected != "" {
		var err error
		key, err = secure.Open(p.scope(id), p.Protected)
		if err != nil {
			return "", err
		}
	} else {
		if !validKeyName(p.KeyEnv) {
			return "", errors.New("密钥环境变量名无效或属于保留名称")
		}
		key = os.Getenv(p.KeyEnv)
	}
	if !validSecret(key) {
		return "", errors.New("请填写 API Key 或设置对应环境变量")
	}
	return key, nil
}
