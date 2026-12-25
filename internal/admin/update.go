package admin

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

const latestRelease = "https://api.github.com/repos/giarld/codex-go/releases/latest"

type updateInfo struct {
	Version string `json:"version,omitempty"`
	URL     string `json:"url,omitempty"`
}

type updateChecker struct {
	transport http.RoundTripper
	mu        sync.Mutex
	until     time.Time
	result    updateInfo
}

// Share one lookup across tabs without holding the gateway's management lock.
func (c *updateChecker) check(ctx context.Context, current string) updateInfo {
	c.mu.Lock()
	defer c.mu.Unlock()
	if time.Now().Before(c.until) {
		return c.result
	}
	r, ok := c.latest(ctx)
	if !ok {
		c.result = updateInfo{}
		if ctx.Err() == nil {
			c.until = time.Now().Add(5 * time.Minute)
		}
		return c.result
	}
	c.result = r.update(current, runtime.GOOS, runtime.GOARCH)
	c.until = time.Now().Add(time.Hour)
	return c.result
}

type release struct {
	Tag        string `json:"tag_name"`
	Draft      bool
	Prerelease bool
	Assets     []struct{ Name, State string }
}

func (c *updateChecker) latest(ctx context.Context) (release, bool) {
	client := http.Client{
		Transport:     c.transport,
		Timeout:       6 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, latestRelease, nil)
	if err != nil {
		return release{}, false
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("User-Agent", "codex-go")
	resp, err := client.Do(req)
	if err != nil {
		return release{}, false
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return release{}, false
	}
	const limit = 1 << 20
	data, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	var r release
	if err != nil || len(data) > limit || json.Unmarshal(data, &r) != nil || r.Tag == "" {
		return release{}, false
	}
	return r, true
}

// Release builds use X.Y.Z, tagged vX.Y.Z. Compare numbers, not tag strings.
func versionParts(version string) []uint64 {
	parts := strings.SplitN(strings.TrimPrefix(version, "v"), ".", 4)
	if len(parts) != 3 {
		return nil
	}
	var result [3]uint64
	for i, part := range parts {
		n, err := strconv.ParseUint(part, 10, 64)
		if err != nil || strconv.FormatUint(n, 10) != part {
			return nil
		}
		result[i] = n
	}
	return result[:]
}

func (r release) update(current, os, arch string) updateInfo {
	have, next := versionParts(current), versionParts(r.Tag)
	if r.Draft || r.Prerelease || have == nil || next == nil || slices.Compare(next, have) <= 0 {
		return updateInfo{}
	}
	version := strings.TrimPrefix(r.Tag, "v")
	name := "codex-go-" + version
	switch {
	case os == "windows" && arch == "amd64":
		name += "-windows-amd64.msi"
	case os == "darwin" && (arch == "amd64" || arch == "arm64"):
		name += "-macos-universal.dmg"
	default:
		return updateInfo{}
	}
	for _, asset := range r.Assets {
		if asset.State == "uploaded" && asset.Name == name {
			// Never follow arbitrary download URLs from release metadata.
			return updateInfo{Version: version, URL: "https://github.com/giarld/codex-go/releases/download/" + r.Tag + "/" + name}
		}
	}
	return updateInfo{}
}
