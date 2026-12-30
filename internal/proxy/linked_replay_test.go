package proxy

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"codex-go/internal/config"
	"github.com/coder/websocket"
)

const (
	oldSearch   = `{"type":"tool_search_call","id":"private-id","call_id":"private-call","execution":"client","status":"completed","arguments":{"query":"private-query"},"encrypted_content":"private-history"}`
	oldResults  = `{"type":"tool_search_output","id":"private-local","call_id":"private-call","execution":"client","status":"completed","tools":[{"type":"function","name":"private-tool"}]}`
	oldPair     = oldSearch + `,` + oldResults
	newTask     = `{"type":"function_call_output","namespace":"agent","name":"automation_run","output":"scheduled task"}`
	newUser     = `{"type":"message","role":"user","content":[{"type":"input_text","text":"continue"}]}`
	visiblePair = `{"type":"function_call","name":"sample","arguments":"{}","call_id":"normal","encrypted_content":"private-other"},{"type":"function_call_output","call_id":"normal","output":"visible"}`
)

func linkedOrigin(c *originCache, account, model string) origin {
	return (&snapshot{origins: c}).routeOrigin(config.Route{ProviderID: "chatgpt/" + account, Model: config.Model{ID: model}}, codexServer, "synthetic")
}

func replayLinked(t *testing.T, o origin, items, mode string) (string, error) {
	t.Helper()
	var buf requestSpool
	defer buf.close()
	var sock *nativeRequest
	body := `{"model":"alias","input":[` + items + `]`
	if mode != "http" {
		sock = new(nativeRequest)
		body += `,"type":"response.create"`
		if mode == "incremental" {
			body += `,"previous_response_id":"last"`
		}
	}
	l := linkedRoute{source: o, route: config.Route{Slug: "alias", Model: config.Model{ID: "target"}}}
	if err := l.body(strings.NewReader(body+`}`), &buf, sock); err != nil {
		return "", err
	}
	raw, err := io.ReadAll(buf.reader())
	if err != nil || !json.Valid(raw) {
		t.Fatalf("invalid body: %v", err)
	}
	return string(raw), nil
}

func TestLinkedProofRetention(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.origins")
	c := loadOrigins(path)
	defer c.saves.Wait()
	o := linkedOrigin(c, "alpha", "target")
	rec := originRecorder{origin: o, linked: true}
	rec.observe([]byte(`{"type":"response.output_item.done","item":`+oldSearch+`}`), true)
	if o.knows("search", "tool_search_call", "private-call") {
		t.Fatal("uncommitted proof")
	}
	rec.observe([]byte(`{"type":"response.completed","response":{"status":"completed","id":"resp","output":[`+oldSearch+`,{"type":"function_call","namespace":"collaboration","name":"send_message","arguments":"{\"message\":\"private-agent\"}"},{"type":"function_call","encrypted_function_args":["private-args"]}]}}`), true)
	// Ordinary traffic from other threads exceeds the old global capacity.
	// A second account and a second model also exhaust their own proof pools.
	other := linkedOrigin(c, "beta", "target")
	model := linkedOrigin(c, "alpha", "other")
	var wg sync.WaitGroup
	for _, b := range []*originCache{c, other.proofs, model.proofs} {
		wg.Go(func() {
			batch := make([]fingerprint, 2*maxOrigins)
			for i := range batch {
				batch[i] = o.tag("response", "", fmt.Sprint(i))
			}
			b.rememberLinked(batch)
		})
	}
	wg.Wait()
	c.saves.Wait()
	verify := func(src origin) {
		t.Helper()
		if !src.knows("agent", "agent_message", "private-agent") {
			t.Fatal("lost agent proof")
		}
		if trusted, _ := src.verify(itemState{Type: "function_call", EncryptedArgs: []string{"private-args"}}); !trusted {
			t.Fatal("lost protected arguments")
		}
		for _, mode := range []string{"http", "ws", "incremental"} {
			items := oldPair
			if mode == "incremental" {
				items = oldResults
			}
			b, err := replayLinked(t, src, items, mode)
			if err != nil || !strings.Contains(b, "private-tool") || strings.Contains(b, "private-local") || strings.Contains(b, omittedSearchNotice) || (mode != "incremental" && !strings.Contains(b, "private-history")) {
				t.Fatalf("lost verified history on %s: %s %v", mode, b, err)
			}
		}
	}
	verify(o)
	for _, foreign := range []origin{other, model} {
		if _, err := replayLinked(t, foreign, oldPair, "http"); !errors.Is(err, errState) || foreign.knows("agent", "agent_message", "private-agent") {
			t.Fatal("wrong scope trusted")
		}
		if b, err := replayLinked(t, foreign, oldPair+`,`+newUser, "http"); err != nil || strings.Contains(b, "private") {
			t.Fatal("foreign proof or tool inventory crossed scope", err)
		}
	}
	if _, err := replayLinked(t, o, strings.Replace(oldPair, "private-history", "forged", 1)+`,`+newUser, "ws"); !errors.Is(err, errState) {
		t.Fatal("accepted altered state under a known call")
	}
	verify(linkedOrigin(loadOrigins(path), "alpha", "target"))
	for _, pool := range []*originCache{c, o.tools, o.proofs} {
		raw, err := os.ReadFile(pool.path)
		if err != nil || len(raw) == 0 || len(raw) > maxOrigins*len(fingerprint{}) || bytes.Contains(raw, []byte("private")) || strings.Contains(filepath.Base(pool.path), "alpha") || strings.Contains(filepath.Base(pool.path), "target") {
			t.Fatal("invalid proof sidecar", err)
		}
	}
	// Even a burst of encrypted function calls cannot evict tool discovery.
	var noise []fingerprint
	for i := range maxOrigins + 1 {
		noise = append(noise, o.tag("state", "function_call", fmt.Sprint(i)))
	}
	o.tools.remember(noise)
	if _, err := replayLinked(t, o, oldPair, "ws"); err != nil {
		t.Fatal(err)
	}
}

func TestLinkedLegacyPromotionAndLRU(t *testing.T) {
	path := filepath.Join(t.TempDir(), "origins")
	c := loadOrigins(path)
	o := linkedOrigin(c, "alpha", "target")
	// v1 files hold untyped MACs. Only authentic hits may be promoted.
	c.remember([]fingerprint{o.tag("search", "tool_search_call", "private-call"), o.tag("state", "tool_search_call", "content:private-history"), o.tag("id", "tool_search_call", "private-id")})
	c = loadOrigins(path)
	defer c.saves.Wait()
	o = linkedOrigin(c, "alpha", "target")
	if _, err := replayLinked(t, o, oldPair, "http"); err != nil {
		t.Fatal(err)
	}
	c.saves.Wait()
	var batch []fingerprint
	for i := range maxOrigins {
		batch = append(batch, o.tag("response", "", fmt.Sprint(i)))
	}
	c.remember(batch)
	if !o.knows("response", "", "0") {
		t.Fatal("missing oldest entry")
	}
	c.remember([]fingerprint{o.tag("response", "", "another")})
	fresh := linkedOrigin(loadOrigins(path), "alpha", "target")
	if !fresh.knows("response", "", "0") || fresh.knows("response", "", "1") {
		t.Fatal("LRU hit did not refresh recency")
	}
	if _, err := replayLinked(t, fresh, oldPair, "http"); err != nil {
		t.Fatal("did not migrate v1 proofs", err)
	}
	if err := os.WriteFile(fresh.proofs.path, []byte("truncated"), 0600); err != nil {
		t.Fatal(err)
	}
	broken := linkedOrigin(loadOrigins(path), "alpha", "target")
	if _, err := replayLinked(t, broken, oldPair, "http"); !errors.Is(err, errState) {
		t.Fatal("corrupt partition granted authority")
	}
}

func TestLinkedColdSearchRecovery(t *testing.T) {
	o := linkedOrigin(loadOrigins(filepath.Join(t.TempDir(), "origins")), "alpha", "target")
	for _, mode := range []string{"ws", "http"} {
		for _, task := range []string{newUser, newTask, `{"role":"user","content":"continue"}`, `{"role":"user","content":[{"type":"input_text","text":"continue"}]}`} {
			second := strings.ReplaceAll(oldPair, "private-call", "private-next")
			b, err := replayLinked(t, o, oldPair+`,`+visiblePair+`,`+second+`,`+task, mode)
			if err != nil || strings.Contains(b, "private") || strings.Contains(b, "tool_search_") || !strings.Contains(b, "visible") || strings.Count(b, omittedSearchNotice) != 1 || !strings.Contains(b, `"role":"user"`) {
				t.Fatalf("%s: wrong recovery %s %v", mode, b, err)
			}
		}
	}
	if o.knows("search", "tool_search_call", "private-call") || len(o.proofs.known) != 0 {
		t.Fatal("recovery invented a proof")
	}
	for _, bad := range []string{
		oldSearch, oldResults, newUser + `,` + oldPair, oldPair + `,` + visiblePair,
		oldPair + `,` + strings.Replace(oldResults, `"client"`, `"server"`, 1) + `,` + newUser,
		oldPair + `,` + newUser + `,` + strings.ReplaceAll(oldPair, "private-call", "different"),
		oldSearch + `,` + newUser + `,` + oldResults, oldPair + `,` + oldPair + `,` + newTask,
		strings.Replace(oldPair, "completed", "in_progress", 1) + `,` + newTask,
		oldSearch + `,` + strings.Replace(oldResults, "completed", "failed", 1) + `,` + newUser,
		oldSearch + `,` + strings.Replace(oldResults, "private-call", "other", 1) + `,` + newTask,
		oldSearch + `,` + strings.Replace(oldResults, `"tools"`, `"not_tools"`, 1) + `,` + newTask,
		oldSearch + `,` + strings.Replace(oldResults, `"tools"`, `"encrypted_content":"private","tools"`, 1) + `,` + newTask,
		strings.Replace(oldPair, `"arguments"`, `"encrypted_function_args":["private"],"arguments"`, 1) + `,` + newTask,
		strings.Replace(oldPair, `"arguments"`, `"file_id":"private","arguments"`, 1) + `,` + newTask,
		oldPair + `,` + strings.ReplaceAll(visiblePair, "normal", "private-call") + `,` + newTask,
		oldPair + `,` + strings.Replace(newTask, "scheduled task", " ", 1),
		oldPair + `,{"role":"user","content":" "}`,
		oldPair + `,{"role":"assistant","content":"continue"}`,
		oldPair + `,{"type":null,"role":"user","content":"continue"}`,
		oldPair + `,{"type":"","role":"user","content":"continue"}`,
		oldPair + `,{"role":"user","call_id":"unmatched","content":"continue"}`,
		oldPair + `,` + newTask + `,{"type":"agent_message","content":[{"type":"encrypted_content","encrypted_content":"private"}]}`,
	} {
		for _, mode := range []string{"ws", "http"} {
			if _, err := replayLinked(t, o, bad, mode); !errors.Is(err, errState) {
				t.Fatalf("unsafe recovery %s: %s %v", mode, bad, err)
			}
		}
	}
	if _, err := replayLinked(t, o, oldPair+`,`+newUser, "incremental"); !errors.Is(err, errState) {
		t.Fatal("omitted an incremental tool result")
	}
}

func TestLinkedRecoveryTransport(t *testing.T) {
	const slug = "chatgpt/alpha/target"
	const prefix = "/native/test/v1"
	var n *Native
	f := setup(t, func(http.ResponseWriter, *http.Request) { t.Error("unexpected third-party request") }, func(g *Gateway) http.Handler { n = NewNative(g); return n })
	defer n.Close()
	life, cancel := context.WithCancel(t.Context())
	defer cancel()
	n.Codex = &mockCodex{routes: mockCatalog(f.g.Config()).Routes, life: life}
	n.routes.Store(&nativeRoutes{lifetime: life, cancel: cancel, prefix: prefix, linked: map[string]bool{slug: true}})
	var frames atomic.Int32
	n.official.Transport = mockLinkedSocket(t, func(w http.ResponseWriter, r *http.Request) {
		b, err := io.ReadAll(r.Body)
		if err != nil || bytes.Contains(b, []byte("private")) || !bytes.Contains(b, []byte("scheduled task")) || !bytes.Contains(b, []byte(omittedSearchNotice)) {
			t.Errorf("bad outbound request %s: %v", b, err)
		}
		fmt.Fprint(w, "data: "+`{"type":"response.completed","response":{"status":"completed","id":"ok"}}`+"\n\n")
	}, &frames)
	send := func(items string, status int) string {
		req := f.req(`{"model":"` + slug + `","input":[` + items + `]}`)
		req.URL.Path = prefix + "/responses"
		return f.do(t, req, status)
	}
	if b := send(oldSearch, 409); !strings.Contains(b, "tool_search_origin_missing") || strings.Contains(b, "private") || !strings.Contains(b, "input[0]") {
		t.Fatal("unsafe or missing HTTP diagnostic", b)
	}
	send(oldPair+`,`+newTask, 200)
	ctx, stop := context.WithTimeout(t.Context(), 5*time.Second)
	defer stop()
	headers := http.Header{}
	headers.Set("Authorization", "Bearer synthetic")
	headers.Set("X-Codex-Routing-Hint", "model="+slug)
	ws, _, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(f.url, "http")+prefix+"/responses", &websocket.DialOptions{HTTPHeader: headers})
	if err != nil {
		t.Fatal(err)
	}
	defer ws.CloseNow()
	sendFrame := func(items string) error {
		raw := `{"type":"response.create","model":"` + slug + `","input":[` + items + `]}`
		if err := ws.Write(ctx, websocket.MessageText, []byte(raw)); err != nil {
			t.Fatal(err)
		}
		_, _, err := ws.Read(ctx)
		return err
	}
	if err := sendFrame(oldPair + `,` + newTask); err != nil {
		t.Fatal(err)
	}
	if err := sendFrame(oldResults); websocket.CloseStatus(err) != websocket.StatusPolicyViolation || !strings.Contains(err.Error(), "tool_search_origin_missing") {
		t.Fatalf("wrong WS diagnostic %v", err)
	}
	if frames.Load() != 2 {
		t.Fatal("unexpected upstream request count", frames.Load())
	}
}

func TestLinkedDelegationReplay(t *testing.T) {
	const delegation = `{"type":"function_call_output","namespace":"codex_app","name":"send_message_to_thread","id":"private-id","output":"<codex_delegation>\n  <source_thread_id>example</source_thread_id>\n  <input>ping</input>\n</codex_delegation>","internal_chat_message_metadata_passthrough":{"secret":"private"}}`
	o := linkedOrigin(loadOrigins(filepath.Join(t.TempDir(), "origins")), "alpha", "target")
	for _, mode := range []string{"http", "ws"} {
		for _, tail := range []string{delegation, newTask + `,` + delegation + `,` + newTask} {
			b, err := replayLinked(t, o, oldPair+`,`+tail, mode)
			if err != nil || strings.Contains(b, "private") || strings.Contains(b, "function_call_output") || !strings.Contains(b, `"role":"user"`) || !strings.Contains(b, "[codex_app.send_message_to_thread]") || !strings.Contains(b, "ping") || strings.Count(b, omittedSearchNotice) != 1 {
				t.Fatalf("%s: wrong delegation replay %s %v", mode, b, err)
			}
		}
		for _, invalid := range []string{
			strings.Replace(delegation, "codex_app", "other", 1),
			strings.Replace(delegation, "send_message_to_thread", "other", 1),
			strings.Replace(delegation, "<codex_delegation>", "", 1),
			strings.Replace(delegation, "</codex_delegation>", "", 1),
			strings.Replace(delegation, `"id":`, `"call_id":"unknown","id":`, 1),
			strings.Replace(delegation, `"id":`, `"encrypted_content":"private","id":`, 1),
		} {
			if _, err := replayLinked(t, o, oldPair+`,`+invalid+`,`+newTask, mode); !errors.Is(err, errState) {
				t.Fatalf("%s: accepted invalid delegation %s: %v", mode, invalid, err)
			}
		}
	}
}
