package startup

import (
	"encoding/xml"
	"errors"
	"os"
	"path/filepath"
	"strings"
)

const label = "local.codex-go.startup"

type agentFile string

// launchd owns the process directly. Run once at login, not after a manual stop.
func launchAgent(home string, args []string) Setting {
	var b strings.Builder
	b.WriteString(xml.Header + `<plist version="1.0"><dict>
<key>Label</key><string>` + label + `</string>
<key>RunAtLoad</key><true/>
<key>ProgramArguments</key><array>`)
	for _, arg := range args {
		b.WriteString("<string>")
		xml.EscapeText(&b, []byte(arg))
		b.WriteString("</string>")
	}
	b.WriteString("</array>\n</dict></plist>\n")
	path := filepath.Join(home, "Library", "LaunchAgents", label+".plist")
	return Setting{store: agentFile(path), entry: b.String()}
}

func (p agentFile) read() (string, error) {
	info, err := os.Lstat(string(p))
	if err != nil {
		return "", err
	}
	if !info.Mode().IsRegular() || info.Size() > 64<<10 {
		return "", errors.New("unexpected login item")
	}
	b, err := os.ReadFile(string(p))
	return string(b), err
}

func (p agentFile) create(entry string) error {
	dir := filepath.Dir(string(p))
	if err := os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	// Publish only a complete plist, without overwriting an existing item.
	f, err := os.CreateTemp(dir, ".codex-go-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	_, err = f.WriteString(entry)
	closeErr := f.Close()
	if err != nil {
		return err
	}
	if closeErr != nil {
		return closeErr
	}
	return os.Link(f.Name(), string(p))
}

func (p agentFile) remove() error { return os.Remove(string(p)) }
