package startup

import (
	"encoding/xml"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// Exercise the full registration lifecycle in an isolated home, including
// on Windows. No test writes to a real login directory or Run key.
func TestLaunchAgent(t *testing.T) {
	home := t.TempDir()
	args := []string{"/Applications/测试 & Example.app/codex-go", LoginFlag, "/tmp/a <b>", "/tmp/o'neil"}
	setting := launchAgent(home, args)
	path := filepath.Join(home, "Library", "LaunchAgents", label+".plist")
	check := func(want bool) {
		t.Helper()
		if got, err := setting.Enabled(); err != nil || got != want {
			t.Fatalf("enabled=%t want %t: %v", got, want, err)
		}
	}
	check(false)
	if _, err := os.Stat(filepath.Join(home, "Library")); !os.IsNotExist(err) {
		t.Fatal("read created a directory")
	}
	for range 2 {
		if err := setting.Set(true); err != nil {
			t.Fatal(err)
		}
		check(true)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var plist struct {
		Args  []string `xml:"dict>array>string"`
		Label string   `xml:"dict>string"`
	}
	if err := xml.Unmarshal(data, &plist); err != nil || !slices.Equal(plist.Args, args) || plist.Label != label || !strings.Contains(string(data), "<key>RunAtLoad</key><true/>") || strings.Contains(string(data), "KeepAlive") {
		t.Fatalf("unexpected launch agent: %s, %v", data, err)
	}
	other := launchAgent(home, append(slices.Clone(args[:3]), "/different"))
	if _, err := other.Enabled(); err == nil || other.Set(false) == nil || other.Set(true) == nil {
		t.Fatal("accepted a different configuration's login item")
	}
	check(true)
	for range 2 {
		if err := setting.Set(false); err != nil {
			t.Fatal(err)
		}
		check(false)
	}
	if err := os.Mkdir(path, 0700); err != nil {
		t.Fatal(err)
	}
	if _, err := setting.Enabled(); err == nil || setting.Set(false) == nil || setting.Set(true) == nil {
		t.Fatal("lost an unreadable item")
	}
}
