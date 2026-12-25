//go:build windows || (darwin && cgo && codexgo_testkeychain)

package config

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestProtectedKeyBinding(t *testing.T) {
	t.Setenv("CODEX_GO_HOME", t.TempDir())
	p := Provider{BaseURL: "https://first.example/v1"}
	if err := p.ProtectKey("a", "sample-secret"); err != nil {
		t.Fatal(err)
	}
	b, _ := json.Marshal(p)
	if strings.Contains(string(b), p.Protected) || strings.Contains(string(b), "sample-secret") {
		t.Fatal("secret in web response")
	}
	if key, err := p.Key("a"); err != nil || key != "sample-secret" {
		t.Fatal("protected key roundtrip")
	}
	if _, err := p.Key("b"); err == nil {
		t.Fatal("wrong provider")
	}
	p.BaseURL = "https://other.example/v1"
	if _, err := p.Key("a"); err == nil {
		t.Fatal("wrong URL")
	}
}
