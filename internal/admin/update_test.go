package admin

import (
	"encoding/json"
	"io"
	"net/http"
	"runtime"
	"strings"
	"testing"
	"time"
)

const sampleRelease = `{
 "tag_name":"v1.10.0",
 "assets":[
  {"name":"codex-go-1.10.0-windows-amd64.msi.sha256","state":"uploaded"},
  {"name":"codex-go-1.10.0-windows-amd64.msi","state":"uploaded","browser_download_url":"https://other.invalid/file"},
  {"name":"codex-go-1.10.0-macos-universal.dmg","state":"uploaded"}
 ]
}`

func TestReleaseUpdate(t *testing.T) {
	var r release
	if err := json.Unmarshal([]byte(sampleRelease), &r); err != nil {
		t.Fatal(err)
	}
	const base = "https://github.com/giarld/codex-go/releases/download/v1.10.0/codex-go-1.10.0-"
	for _, tc := range []struct{ current, os, arch, suffix string }{
		{"1.9.9", "windows", "amd64", "windows-amd64.msi"},
		{"v1.9.10", "darwin", "arm64", "macos-universal.dmg"},
		{"0.99.0", "darwin", "amd64", "macos-universal.dmg"},
		{"1.10.0", "windows", "amd64", ""},
		{"1.10.1", "windows", "amd64", ""},
		{"dev", "windows", "amd64", ""},
		{"1.9.9", "linux", "amd64", ""},
	} {
		want := updateInfo{}
		if tc.suffix != "" {
			want = updateInfo{Version: "1.10.0", URL: base + tc.suffix}
		}
		if got := r.update(tc.current, tc.os, tc.arch); got != want {
			t.Errorf("%+v: got %+v, want %+v", tc, got, want)
		}
	}
	for _, tag := range []string{"v1.10.0-beta.1", "1.10", "v01.10.0", "v1.10.0/..", "v1.10.0.0"} {
		if versionParts(tag) != nil {
			t.Errorf("accepted %q", tag)
		}
	}
	for _, body := range []string{
		`{"draft":true,` + sampleRelease[1:],
		`{"prerelease":true,` + sampleRelease[1:],
		strings.Replace(sampleRelease, `msi","state":"uploaded"`, `msi","state":"new"`, 1),
	} {
		var unavailable release
		if err := json.Unmarshal([]byte(body), &unavailable); err != nil {
			t.Fatal(err)
		}
		if got := unavailable.update("1.9.9", "windows", "amd64"); got != (updateInfo{}) {
			t.Errorf("unexpected update: %+v", got)
		}
	}
}

type releaseTransport func(*http.Request) (*http.Response, error)

func (f releaseTransport) RoundTrip(req *http.Request) (*http.Response, error) { return f(req) }

func TestReleaseLookup(t *testing.T) {
	calls := 0
	status, body := http.StatusOK, sampleRelease
	c := updateChecker{transport: releaseTransport(func(req *http.Request) (*http.Response, error) {
		calls++
		if req.Method != "GET" || req.URL.String() != "https://api.github.com/repos/giarld/codex-go/releases/latest" || req.Body != nil || req.Header.Get("User-Agent") == "" {
			t.Fatal("unexpected release request")
		}
		for key := range req.Header {
			if key != "Accept" && key != "User-Agent" {
				t.Errorf("unexpected header %q", key)
			}
		}
		return &http.Response{StatusCode: status, Header: http.Header{"Location": {"https://other.invalid/"}}, Body: io.NopCloser(strings.NewReader(body))}, nil
	})}
	ctx := t.Context()
	var r release
	if err := json.Unmarshal([]byte(sampleRelease), &r); err != nil {
		t.Fatal(err)
	}
	want := r.update("1.9.9", runtime.GOOS, runtime.GOARCH)
	for range 2 {
		if got := c.check(ctx, "1.9.9"); got != want {
			t.Fatalf("got %+v, want %+v", got, want)
		}
	}
	if calls != 1 || time.Until(c.until) < 59*time.Minute {
		t.Fatal("missing release cache")
	}
	for _, bad := range []struct {
		code int
		data string
	}{
		{302, sampleRelease}, {403, sampleRelease}, {404, ""}, {200, "{"}, {200, sampleRelease + strings.Repeat(" ", 1<<20)},
	} {
		status, body = bad.code, bad.data
		c.until = time.Time{}
		before := calls
		for range 2 {
			if got := c.check(ctx, "1.9.9"); got != (updateInfo{}) {
				t.Errorf("unexpected update: %+v", got)
			}
		}
		if calls != before+1 || time.Until(c.until) > 5*time.Minute {
			t.Fatal("unexpected retry or redirect")
		}
	}
}
