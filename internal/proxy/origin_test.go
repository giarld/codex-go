package proxy

import (
	"bytes"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"codex-go/internal/integration"
)

func TestOriginCompactReplay(t *testing.T) {
	const checkpoint = `{"type":"compaction","id":"cp-42","encrypted_content":"opaque-checkpoint"}`
	const output = `{"id":"response-42","object":"response.compaction","output":[` + checkpoint + `]}`
	const replay = `{"input":[` + checkpoint + `,{"type":"item_reference","id":"cp-42"}],"previous_response_id":"response-42","model":"a/alias"}`
	var requests atomic.Int32
	f := setup(t, func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		if r.URL.Path == "/a/v1/responses/compact" {
			fmt.Fprint(w, output)
			return
		}
		body, _ := io.ReadAll(r.Body)
		if r.URL.Path != "/a/v1/responses" || string(body) != strings.Replace(replay, "a/alias", "target", 1) {
			t.Errorf("unexpected replay %s: %s", r.URL.Path, body)
		}
		fmt.Fprint(w, "{}")
	})
	// Neither a rejected request nor a matching alias establishes ownership.
	const only = `{"model":"a/alias","input":[` + checkpoint + `]}`
	f.do(t, f.req(only), 409)
	f.do(t, f.req(only), 409)
	r := f.req(`{"model":"a/alias","input":"synthetic"}`)
	r.URL.Path += "/compact"
	if got := f.do(t, r, 200); got != output {
		t.Fatal(got)
	}
	f.do(t, f.req(replay), 200)
	for _, body := range []string{
		strings.Replace(only, "a/alias", "b/alias", 1),
		strings.Replace(only, "opaque-checkpoint", "unseen", 1),
		strings.Replace(only, "compaction", "other", 1),
		strings.Replace(only, "]", `,{"type":"compaction","encrypted_content":"unseen"}]`, 1),
		`{"model":"b/alias","previous_response_id":"response-42"}`,
		`{"model":"b/alias","input":[{"type":"item_reference","id":"cp-42"}]}`,
	} {
		f.do(t, f.req(body), 409)
	}
	if requests.Load() != 2 {
		t.Fatal("unverified history reached upstream")
	}
	if err := f.g.Reload(); err != nil {
		t.Fatal(err)
	}
	f.do(t, f.req(replay), 200)
	if err := f.g.Save(f.g.Config().File, f.g.Config().Revision); err != nil {
		t.Fatal(err)
	}
	f.do(t, f.req(replay), 200)
	cache, err := os.ReadFile(f.path + ".origins")
	if err != nil || len(cache) == 0 {
		t.Fatal("missing origin cache", err)
	}
	for _, raw := range []string{"opaque-checkpoint", "secret-a", "cp-42", "response-42", "synthetic"} {
		if bytes.Contains(cache, []byte(raw)) {
			t.Fatal("plaintext found in origin cache")
		}
	}
	restarted, err := New(f.path)
	if err != nil {
		t.Fatal(err)
	}
	defer restarted.Close()
	s := restarted.active.Load()
	if _, _, err := s.routeRequest([]byte(replay)); err != nil {
		t.Fatal("unable to resume after restart", err)
	}
	// Isolate each binding independently, including reusing a provider slug.
	route := s.cfg.Routes["a/alias"]
	provider := s.cfg.Providers["a"]
	for _, change := range []string{"provider", "model", "endpoint", "key"} {
		modified := route
		p := provider
		switch change {
		case "provider":
			modified.ProviderID = "b"
		case "model":
			modified.Model.ID = "new-target"
		case "endpoint":
			p.BaseURL += "/other"
		}
		s.cfg.Providers[modified.ProviderID] = p
		s.secrets.Keys[modified.ProviderID] = "secret-a"
		if change == "key" {
			s.secrets.Keys[modified.ProviderID] = "rotated"
		}
		s.cfg.Routes["a/alias"] = modified
		if _, _, err := s.routeRequest([]byte(only)); err == nil {
			t.Fatal("accepted changed", change)
		}
	}
}

func TestOriginStreamReplay(t *testing.T) {
	const tool = `{"type":"future_tool","encrypted_content":"opaque-tool","id":"original","future":1.230e+04}`
	const reason = `{"type":"reasoning","encrypted_content":"opaque-reason"}`
	const search = `{"type":"web_search_call","id":"search","encrypted_content":"opaque-search"}`
	const user = `{"type":"message","role":"user","content":"hello"}`
	const prefix = `{"model":"a/alias","input":[`
	const suffix = `]}`
	var n *Native
	var requests atomic.Int32
	f := setup(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer secret-a" || r.Header.Get("ChatGPT-Account-ID") != "" {
			t.Error("credentials crossed boundary")
		}
		switch requests.Add(1) {
		case 1:
			w.Header().Set("Content-Type", "text/event-stream")
			fmt.Fprintf(w, "data: {\"type\":\"response.output_item.done\",\ndata: \"item\":%s}\n\n", tool)
			fmt.Fprintf(w, "data: {\"type\":\"response.completed\",\"response\":{\"model\":\"target\",\"output\":[%s,%s]}}\n\n", reason, search)
		case 2:
			b, _ := io.ReadAll(r.Body)
			want := `{"model":"target","input":[` + strings.Join([]string{user, tool, reason, search}, ",") + suffix
			if string(b) != want {
				t.Errorf("mixed history: %s", b)
			}
			fmt.Fprint(w, "{}")
		default:
			t.Error("unverified request reached upstream")
		}
	}, func(g *Gateway) http.Handler { n = NewNative(g); return n })
	n.Set(integration.Plan{Active: true, Prefix: "/native/mock/v1", Official: []integration.Mode{{Slug: "native"}}})
	send := func(body string, code int) string {
		r := f.req(body)
		r.URL.Path = "/native/mock/v1/responses"
		r.Header.Set("ChatGPT-Account-ID", "private")
		return f.do(t, r, code)
	}
	if got := send(prefix+user+suffix, 200); !strings.Contains(got, "a/alias") {
		t.Fatal(got)
	}
	regenerated := strings.Replace(reason, "{", `{"id":"foreign","internal_chat_message_metadata_passthrough":{"private":true},`, 1)
	foreign := `{"type":"reasoning","encrypted_content":"unverified"}`
	send(prefix+strings.Join([]string{user, tool, regenerated, foreign, search}, ",")+suffix, 200)
	send(prefix+strings.Replace(tool, "opaque-tool", "forged", 1)+suffix, 409)
	send(prefix+strings.Replace(tool, "{", `{"file_id":"foreign",`, 1)+suffix, 409)
	send(prefix+strings.Replace(tool, "{", `{"encrypted_function_args":["foreign"],`, 1)+suffix, 409)
	send(prefix+strings.Replace(tool, "{", `{"Encrypted_content":"foreign",`, 1)+suffix, 400)
}

func TestOriginUnsuccessfulResponse(t *testing.T) {
	const item = `{"type":"compaction","encrypted_content":"no-proof"}`
	var count atomic.Int32
	f := setup(t, func(w http.ResponseWriter, r *http.Request) {
		switch count.Add(1) {
		case 1:
			w.WriteHeader(400)
			fmt.Fprint(w, `{"output":[`+item+`]}`)
		case 2:
			fmt.Fprint(w, `{"status":"failed","output":[`+item+`]}`)
		case 3, 4:
			w.Header().Set("Content-Type", "text/event-stream")
			fmt.Fprint(w, "data: "+`{"type":"response.output_item.done","item":`+item+"}\n\n")
			if count.Load() == 4 {
				fmt.Fprint(w, "data: {\"type\":\"response.failed\"}\n\n")
			}
		default:
			t.Error("unexpected request")
		}
	})
	for _, code := range []int{400, 200, 200, 200} {
		f.do(t, f.req(`{"model":"a/alias","input":"synthetic"}`), code)
		f.do(t, f.req(`{"model":"a/alias","input":[`+item+`]}`), 409)
	}
}

func TestOriginCacheBounds(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.toml.origins")
	o := origin{cache: loadOrigins(path)}
	var batch []fingerprint
	for i := 0; i <= maxOrigins; i++ {
		batch = append(batch, o.tag("response", "", fmt.Sprint(i)))
	}
	o.cache.remember(batch)
	o.cache = loadOrigins(path)
	if len(o.cache.known) != maxOrigins || o.knows("response", "", "0") || !o.knows("response", "", "1") {
		t.Fatal("cache eviction or persistence failed")
	}
	if err := os.WriteFile(path, []byte("truncated"), 0600); err != nil {
		t.Fatal(err)
	}
	if len(loadOrigins(path).known) != 0 {
		t.Fatal("read a truncated cache")
	}
	o.cache = loadOrigins(filepath.Join(t.TempDir(), "missing", "origin"))
	o.cache.remember(batch[:1])
	if !o.knows("response", "", "0") {
		t.Fatal("failed disk write disabled in-memory replay")
	}
}
