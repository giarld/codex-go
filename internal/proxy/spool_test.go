package proxy

import (
	"bytes"
	"crypto/sha256"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"testing/iotest"
	"time"

	"codex-go/internal/integration"
)

func TestRequestSpool(t *testing.T) {
	var spool requestSpool
	defer spool.close()
	block := bytes.Repeat([]byte("private!"), spoolBlock/8)
	if _, err := spool.Write(block); err != nil || spool.file != nil {
		t.Fatal("small request should stay in memory", err)
	}
	if _, err := spool.Write(append(bytes.Clone(block), block...)); err != nil {
		t.Fatal(err)
	}
	path := spool.file.Name()
	encrypted, err := os.ReadFile(path)
	if err != nil || bytes.Contains(encrypted, block[:32]) {
		t.Fatal("missing or plaintext spill", err)
	}
	for range 2 {
		got, err := io.ReadAll(spool.reader())
		if err != nil || !bytes.Equal(got, bytes.Repeat(block, 3)) {
			t.Fatal("replay mismatch", err)
		}
	}
	// Identical plaintext blocks still must not be interchangeable on disk.
	if _, err := spool.file.WriteAt(encrypted[len(encrypted)/2:], 0); err != nil {
		t.Fatal(err)
	}
	if n, err := io.Copy(io.Discard, spool.reader()); !errors.Is(err, errSpool) || n != 0 {
		t.Fatal("accepted a reordered block", n, err)
	}
	spool.close()
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatal("temporary file not removed")
	}
}

// Stream the test history too, so the test itself needs no huge buffer.
func largeHistory(start, end string) io.Reader {
	item := `{"type":"message","role":"user","content":"` + strings.Repeat("a", 256<<10) + `"},`
	parts := []io.Reader{strings.NewReader(start)}
	for range 256 {
		parts = append(parts, strings.NewReader(item))
	}
	return io.MultiReader(append(parts, strings.NewReader(end))...)
}

func TestNativeLargeWire(t *testing.T) {
	const prefix = "/native/mock/v1"
	const start = `{"input":[`
	const end = `{"type":"message","role":"user","content":"continue"}],"model":"`
	var n *Native
	var calls atomic.Int32
	check := func(r *http.Request, model string) {
		calls.Add(1)
		got, want := sha256.New(), sha256.New()
		size, err := io.Copy(got, r.Body)
		io.Copy(want, largeHistory(start, end+model+`"}`))
		if err != nil || size <= 64<<20 || size != r.ContentLength || !bytes.Equal(got.Sum(nil), want.Sum(nil)) {
			t.Errorf("large request mismatch, size=%d content-length=%d err=%v", size, r.ContentLength, err)
		}
	}
	f := setup(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer secret-a" || r.Header.Get("ChatGPT-Account-ID") != "" {
			t.Error("native credentials forwarded")
		}
		check(r, "target")
		io.WriteString(w, "{}")
	}, func(g *Gateway) http.Handler { n = NewNative(g); return n })
	defer n.Close()
	n.Set(integration.Plan{Active: true, Prefix: prefix, Official: []integration.Mode{{Slug: "native"}}})
	n.official.Transport = roundTrip(func(r *http.Request) (*http.Response, error) {
		check(r, "native")
		return httptest.NewRecorder().Result(), nil
	})
	f.client.Timeout = 45 * time.Second
	send := func(body io.Reader, code int) {
		r := f.req("")
		r.URL.Path = prefix + "/responses"
		r.Header.Set("ChatGPT-Account-ID", "test")
		r.Body = io.NopCloser(body)
		r.ContentLength = -1
		f.do(t, r, code)
	}
	send(largeHistory(start, end+`native"}`), 200)
	send(largeHistory(`{"client_metadata":{"id":"private"},"input":[`, end+`a/alias"}`), 200)
	padding := strings.Repeat("x", spoolBlock+1)
	send(strings.NewReader(`{"model":"native","input":"`+padding+`","Model":"a/alias"}`), 400)
	send(strings.NewReader(`{"input":[{"type":"message","role":"user","content":"`+padding+`"},{"type":"compaction","encrypted_content":"unknown"},{"type":"item_reference","id":"foreign"}],"model":"a/alias"}`), 409)
	if calls.Load() != 2 {
		t.Fatal("invalid request reached upstream")
	}
}

func TestNativeSpoolFailure(t *testing.T) {
	f := setup(t, func(http.ResponseWriter, *http.Request) { t.Error("unexpected upstream request") })
	n := NewNative(f.g)
	defer n.Close()
	const prefix = "/native/mock/v1"
	n.Set(integration.Plan{Active: true, Prefix: prefix, Official: []integration.Mode{{Slug: "native"}}})
	n.official.Transport = roundTrip(func(*http.Request) (*http.Response, error) {
		t.Error("unexpected official request")
		return nil, errors.New("unexpected")
	})
	dir := t.TempDir()
	temp := func(path string) {
		for _, key := range []string{"TMPDIR", "TMP", "TEMP"} {
			t.Setenv(key, path)
		}
	}
	request := func(body io.Reader, code int) {
		t.Helper()
		r := httptest.NewRequest("POST", prefix+"/responses", body)
		r.Host = f.g.Addr()
		r.Header.Set("Authorization", "Bearer test")
		rec := httptest.NewRecorder()
		n.ServeHTTP(rec, r)
		if rec.Code != code || strings.Contains(rec.Body.String(), dir) {
			t.Fatalf("unexpected error %d %s", rec.Code, rec.Body)
		}
		if files, err := os.ReadDir(dir); err != nil || len(files) != 0 {
			t.Fatalf("temporary file left behind: %v %v", files, err)
		}
	}
	temp(dir)
	payload := `{"input":"` + strings.Repeat("x", spoolBlock+10)
	request(io.MultiReader(strings.NewReader(payload), iotest.ErrReader(io.ErrUnexpectedEOF)), 400)
	request(strings.NewReader(payload+`","model":"a/alias","previous_response_id":"unknown"}`), 409)
	temp(filepath.Join(dir, "missing"))
	request(strings.NewReader(payload+`","model":"native"}`), 507)
}
