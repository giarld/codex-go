package startup

import (
	"slices"
	"strings"
	"testing"

	"golang.org/x/sys/windows"
)

func TestWindowsLoginCommand(t *testing.T) {
	args := []string{`C:\Program Files\codex-go.exe`, LoginFlag, `D:\本地 & test\`, `C:\Test User\配置`}
	s := platform(args)
	got, err := windows.DecomposeCommandLine(s.entry)
	if err != nil || s.err != nil || !slices.Equal(got, args) {
		t.Fatalf("command line roundtrip: %q %v %v", got, err, s.err)
	}
	args[2] += strings.Repeat("🌳", 105)
	if platform(args).err == nil {
		t.Fatal("accepted overlong command")
	}
}
