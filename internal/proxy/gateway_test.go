package proxy

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"codex-go/internal/config"
)

const token = "local-test-token-000000000000000000000000000000"
const admin = "local-admin-test-000000000000000000000000000000"

type fixture struct {
	g                 *Gateway
	url, path, source string
	client            *http.Client
}

func setup(t testing.TB, h http.HandlerFunc, wrap ...func(*Gateway) http.Handler) *fixture {
	t.Helper()
	t.Setenv(config.TokenEnv, token)
	t.Setenv(config.AdminEnv, admin)
	var conf strings.Builder
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	fmt.Fprintf(&conf, "[server]\nhost='127.0.0.1'\nport=%d\n", ln.Addr().(*net.TCPAddr).Port)
	for _, p := range []string{"a", "b"} {
		up := httptest.NewServer(h)
		t.Cleanup(up.Close)
		t.Setenv("MOCK_"+p, "secret-"+p)
		fmt.Fprintf(&conf, `
[providers.%[1]s]
enabled=true
name='%[1]s'
type='openai-responses'
base_url='%[2]s/%[1]s/v1'
api_key_env='MOCK_%[1]s'
allow_loopback=true
allow_http=true
[[providers.%[1]s.models]]
enabled=true
id='target'
alias='alias'
`, p, up.URL)
	}
	path := filepath.Join(t.TempDir(), "config.toml")
	if err := os.WriteFile(path, []byte(conf.String()), 0600); err != nil {
		t.Fatal(err)
	}
	g, err := New(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(g.Close)
	var handler http.Handler = g
	if len(wrap) > 0 {
		handler = wrap[0](g)
	}
	srv := httptest.NewUnstartedServer(handler)
	srv.Listener.Close()
	srv.Listener = ln
	srv.Start()
	t.Cleanup(srv.Close)
	client := srv.Client()
	client.Timeout = 10 * time.Second
	return &fixture{g, srv.URL, path, conf.String(), client}
}
func (f *fixture) req(body string) *http.Request {
	req, _ := http.NewRequest(http.MethodPost, f.url+"/v1/responses", strings.NewReader(body))
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")
	return req
}
func (f *fixture) do(t testing.TB, r *http.Request, code int) string {
	t.Helper()
	res, err := f.client.Do(r)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	b, err := io.ReadAll(res.Body)
	if err != nil || res.StatusCode != code {
		t.Fatalf("expected %d got %d: %s (%v)", code, res.StatusCode, b, err)
	}
	return string(b)
}

func TestRoutesAndIsolation(t *testing.T) {
	var count atomic.Int32
	f := setup(t, func(w http.ResponseWriter, r *http.Request) {
		count.Add(1)
		p := strings.Split(r.URL.Path, "/")[1]
		if r.Header.Get("Authorization") != "Bearer secret-"+p || r.Header.Get("Cookie") != "" || r.Header.Get("X-Api-Key") != "" || r.Header.Get("X-Codex-Turn-State") != "" || r.Header.Get("ChatGPT-Account-ID") != "" || r.Header.Get("OpenAI-Organization") != "" {
			t.Error("leaked or wrong credentials")
		}
		body, _ := io.ReadAll(r.Body)
		if !json.Valid(body) || strings.Contains(string(body), "private") || !strings.Contains(string(body), `"model":"target"`) || !strings.Contains(string(body), `"future":1.2300e+30`) || !strings.Contains(string(body), `"model":"leave"`) {
			t.Errorf("body mismatch %s", body)
		}
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Set-Cookie", "id=bad")
		fmt.Fprintf(w, `{"model":"target","output":[{"model":"leave"}],"path":"%s"}`, r.URL.Path)
	})
	for _, p := range []string{"a", "b"} {
		r := f.req(` {"client_metadata":{"id":"private"},"model":"` + p + `/alias","prompt_cache_key":"private","future":1.2300e+30,"tools":[{"model":"leave"}],"input":[{"type":"function_call","call_id":"c1","arguments":"{}"},{"type":"function_call_output","call_id":"c1","output":"ok"},{"role":"user","content":[{"type":"input_image","image_url":"data:image/png;base64,AA"}]}],"reasoning":{"effort":"low"},"user":"private"}`)
		if p == "b" {
			r.URL.Path += "/compact"
		}
		for _, k := range []string{"Cookie", "X-Api-Key", "X-Codex-Turn-State", "OpenAI-Organization"} {
			r.Header.Set(k, "private")
		}
		b := f.do(t, r, 200)
		if b != `{"model":"`+p+`/alias","output":[{"model":"leave"}],"path":"/`+p+r.URL.Path+`"}` {
			t.Fatal(b)
		}
	}
	if count.Load() != 2 {
		t.Fatal(count.Load())
	}
}

func TestRejectBeforeDial(t *testing.T) {
	f := setup(t, func(w http.ResponseWriter, r *http.Request) { t.Error("unexpected outbound request") })
	for _, body := range []string{`{"model":"a/alias","m\u006fdel":"b/alias"}`, `{"model":"a/alias","Model":"x"}`, `{"model":"a/alias"} {}`, `{"model":"openai/x"}`, `{"model":"gpt-6.3-astra"}`, `{"model":"unknown/alias"}`, `{"model":false}`, `{}`, `null`, `[]`, `{"model":"a/alias",}`} {
		f.do(t, f.req(body), 400)
	}
	for _, field := range []string{`"previous_response_id":"r"`, `"conversation":"c"`, `"input":[{"type":"reasoning","encrypted_content":"opaque"}]`, `"input":[{"type":"item_reference","id":"r"}]`, `"input":[{"type":"function_call_output","call_id":"bad"}]`, `"input":[{"type":"compaction"}]`, `"input":[{"role":"user","content":[{"file_id":"f"}]}]`} {
		f.do(t, f.req(`{"model":"a/alias",`+field+`}`), 409)
	}
	for _, h := range []string{"Origin", "Sec-Fetch-Site", "ChatGPT-Account-ID", "Host", "Authorization", "Upgrade", "Content-Encoding"} {
		r := f.req(`{"model":"a/alias"}`)
		r.Header.Set(h, "bad")
		code := 403
		switch h {
		case "Host":
			r.Host = "untrusted.example"
		case "Authorization":
			code = 401
		case "Upgrade":
			code = 400
		case "Content-Encoding":
			code = 415
		}
		f.do(t, r, code)
	}
}

func TestFlushAndCancel(t *testing.T) {
	cancelled := make(chan struct{})
	f := setup(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, "event: response.created\r\ndata: {\"response\":\r\ndata: {\"model\":\"target\"}}\r\n\r\n")
		w.(http.Flusher).Flush()
		select {
		case <-r.Context().Done():
			close(cancelled)
		case <-time.After(4 * time.Second):
			t.Error("cancel timeout")
		}
	})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	res, err := f.client.Do(f.req(`{"model":"a/alias","stream":true}`).WithContext(ctx))
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	rd := bufio.NewReader(res.Body)
	var first string
	for {
		line, err := rd.ReadString('\n')
		if err != nil {
			t.Fatal(err)
		}
		first += line
		if strings.TrimSpace(line) == "" {
			break
		}
	}
	if !strings.Contains(first, "a/alias") {
		t.Fatal(first)
	}
	cancel()
	select {
	case <-cancelled:
	case <-time.After(2 * time.Second):
		t.Fatal("request was not cancelled")
	}
}

func TestParallelStreamsAndReload(t *testing.T) {
	f := setup(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, ": ping\n\ndata: {\"type\":\"response.function_call_arguments.delta\",\"delta\":\"model\"}\n\n")
		w.(http.Flusher).Flush()
		fmt.Fprint(w, "data: {\"type\":\"response.completed\",\"response\":{\"model\":\"target\"}}\n\ndata: [DONE]\n\n")
	})
	var wg sync.WaitGroup
	for i := range 12 {
		wg.Go(func() {
			p := []string{"a", "b"}[i%2]
			b := f.do(t, f.req(`{"model":"`+p+`/alias","stream":true}`), 200)
			if !strings.Contains(b, p+"/alias") || !strings.Contains(b, `"delta":"model"`) || !strings.HasSuffix(b, "[DONE]\n\n") {
				t.Error(b)
			}
		})
	}
	if err := os.WriteFile(f.path, []byte("[bad"), 0600); err != nil {
		t.Fatal(err)
	}
	if f.g.Reload() == nil {
		t.Fatal("corruption not detected")
	}
	wg.Wait()
	if err := os.WriteFile(f.path, []byte(strings.ReplaceAll(f.source, "alias='alias'", "alias='changed'")), 0600); err != nil {
		t.Fatal(err)
	}
	if err := f.g.Reload(); err != nil {
		t.Fatal(err)
	}
	f.do(t, f.req(`{"model":"a/alias"}`), 400)
	f.do(t, f.req(`{"model":"b/changed"}`), 200)
}

func TestNoRetryOrRedirect(t *testing.T) {
	var hits atomic.Int32
	f := setup(t, func(w http.ResponseWriter, r *http.Request) {
		switch hits.Add(1) {
		case 1:
			w.Header().Set("Retry-After", "17")
			w.Header().Set("Set-Cookie", "bad=1")
			http.Error(w, "busy", 429)
		case 2:
			http.Redirect(w, r, "/not-allowed", 307)
		default:
			conn, _, _ := w.(http.Hijacker).Hijack()
			conn.Close()
		}
	})
	const body = `{"model":"b/alias"}`
	res, err := f.client.Do(f.req(body))
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(res.Body)
	res.Body.Close()
	if res.StatusCode != 429 || res.Header.Get("Retry-After") != "17" || res.Header.Get("Set-Cookie") != "" || string(b) != "busy\n" {
		t.Fatal(string(b))
	}
	f.do(t, f.req(body), 502)
	f.do(t, f.req(body), 502)
	if hits.Load() != 3 {
		t.Fatal("unexpected replay")
	}
}

func TestControlIsolation(t *testing.T) {
	f := setup(t, func(w http.ResponseWriter, r *http.Request) { t.Error("unexpected outbound request") })
	r := f.req("")
	r.URL.Path = "/_control/stop"
	f.do(t, r, 403)
	r.Header.Set("Authorization", "Bearer "+admin)
	r.URL.Path = "/v1/models"
	r.Method = "GET"
	f.do(t, r, 401)
	r.Header.Set("Authorization", "Bearer "+token)
	if b := f.do(t, r, 200); !strings.Contains(b, "b/alias") || strings.Contains(b, "secret-") {
		t.Fatal("bad catalog")
	}
	r.URL.Path = "/_control/stop"
	r.Method = "POST"
	r.Header.Set("Authorization", "Bearer "+admin)
	f.do(t, r, 204)
	select {
	case <-f.g.Done():
	default:
		t.Fatal("stop failed")
	}
}
