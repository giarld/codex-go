//go:build cgo && codexgo_testkeychain

package secure

import (
	"encoding/base64"
	"strings"
	"testing"
)

func TestKeychainProtection(t *testing.T) {
	t.Setenv("CODEX_GO_HOME", t.TempDir())
	const scope = "web/127.0.0.1:10101"
	const secret = "synthetic-only"
	local.aead = nil
	t.Cleanup(func() { local.aead = nil })
	if _, err := keychainKey(false); err == nil {
		t.Fatal("opening an unknown item should not create a key")
	}
	a, err := Seal(scope, secret)
	if err != nil || strings.Contains(a, secret) || !strings.HasPrefix(a, prefix) {
		t.Fatalf("seal: %v", err)
	}
	local.aead = nil
	b, err := Seal(scope, secret)
	if err != nil || b == a {
		t.Fatalf("expected fresh nonce: %v", err)
	}
	if got, err := Open(scope, a); err != nil || got != secret {
		t.Fatalf("Keychain reload: %v", err)
	}
	for _, other := range []string{"", "web/127.0.0.1:10102", "provider/a/https://example.invalid"} {
		if _, err := Open(other, a); err == nil {
			t.Fatal("wrong scope")
		}
	}
	data, err := base64.StdEncoding.DecodeString(strings.TrimPrefix(a, prefix))
	if err != nil {
		t.Fatal(err)
	}
	data[len(data)-1] ^= 1
	for _, bad := range []string{"", "foreign", prefix + "bad!", prefix + base64.StdEncoding.EncodeToString(data)} {
		if _, err := Open(scope, bad); err == nil {
			t.Fatal("accepted damaged credential")
		}
	}
	local.aead = nil
	t.Setenv("CODEX_GO_HOME", t.TempDir())
	if _, err := Seal(scope, secret); err != nil {
		t.Fatal(err)
	}
	if _, err := Open(scope, a); err == nil {
		t.Fatal("another keychain decrypted this credential")
	}
}
