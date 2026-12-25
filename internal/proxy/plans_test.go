package proxy

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"codex-go/internal/config"
	"codex-go/internal/integration"
	plans "codex-go/internal/subscription"
)

func mockCatalog(c *config.Config) *config.Config {
	v := []plans.View{}
	for _, name := range []string{"alpha", "beta"} {
		v = append(v, plans.View{ID: config.PlanPrefix + name, Name: name, Models: []config.Model{{ID: "target", DisplayName: "Same", Enabled: true}}})
	}
	return plans.Catalog(c, v)
}

func TestPlanEventStream(t *testing.T) {
	for _, tc := range []struct {
		mime, body string
		status     int
		stream     bool
	}{
		{"", "event: response.created\ndata: {}\n\n", 200, true},
		{"text/plain", "data: {}\r\n\r\n", 200, true},
		{"application/octet-stream", ": heartbeat\n\n", 200, true},
		{"application/json", `{"model":"test"}`, 200, false},
		{"text/plain", "error", 200, false},
		{"text/plain", "data: {}\n\n", 400, false},
	} {
		res := &http.Response{StatusCode: tc.status, Header: http.Header{"Content-Type": []string{tc.mime}}, Body: io.NopCloser(strings.NewReader(tc.body))}
		normalizePlanStream(res)
		got, err := io.ReadAll(res.Body)
		res.Body.Close()
		if err != nil || string(got) != tc.body || (res.Header.Get("Content-Type") == "text/event-stream") != tc.stream {
			t.Fatalf("invalid stream handling for %q: %q", tc.body, got)
		}
	}
}

func TestLinkedAgentProvenance(t *testing.T) {
	const agent = `{"input":[{"type":"agent_message","author":"/root","recipient":"/root/child","id":"foreign","internal_chat_message_metadata_passthrough":{"private":"x"},"content":[{"type":"input_text","text":"New task"},{"type":"encrypted_content","encrypted_content":"opaque-task"}]}]}`
	const call = `{"type":"response.output_item.done","item":{"type":"function_call","namespace":"collaboration","name":"spawn_agent","arguments":"{\"message\":\"opaque-task\"}"}}`
	const completed = `{"type":"response.completed","response":{"status":"completed"}}`
	s := &snapshot{origins: loadOrigins(filepath.Join(t.TempDir(), "origin"))}
	originFor := func(id, model string) origin {
		return s.routeOrigin(config.Route{ProviderID: id, Model: config.Model{ID: model}}, codexServer, "synthetic")
	}
	src := originFor("chatgpt/one", "target")
	check := func(src origin, raw string, allowed bool) {
		t.Helper()
		var spool requestSpool
		defer spool.close()
		err := (linkedRoute{source: src, route: config.Route{Model: config.Model{ID: "target"}}}).body(strings.NewReader(raw), &spool, nil)
		if (err == nil) != allowed {
			t.Fatalf("unexpected agent message decision: allowed=%v err=%v", allowed, err)
		}
		if allowed {
			b, err := io.ReadAll(spool.reader())
			if err != nil || !bytes.Contains(b, []byte("opaque-task")) || bytes.Contains(b, []byte("private")) || bytes.Contains(b, []byte("foreign")) {
				t.Fatal("incorrect agent message replay")
			}
		}
	}
	for _, other := range []string{"unrelated", "send_message_to_user_async"} {
		rec := originRecorder{origin: src}
		rec.observe([]byte(strings.Replace(call, "spawn_agent", other, 1)), true)
		rec.observe([]byte(completed), true)
		check(src, agent, false)
	}
	rec := originRecorder{origin: src}
	rec.observe([]byte(call), true)
	check(src, agent, false)
	rec.observe([]byte(completed), true)
	check(src, agent, true)
	check(originFor("chatgpt/two", "target"), agent, false)
	check(originFor("chatgpt/one", "another"), agent, false)
	check(src, strings.Replace(agent, "opaque-task", "other", 1), false)
	check(src, strings.Replace(agent, "agent_message", "message", 1), false)
	check(src, strings.Replace(agent, `"type":"encrypted_content"`, `"type":"input_text"`, 1), false)
}

func TestLinkedToolSearchReplay(t *testing.T) {
	const call = `{"type":"tool_search_call","id":"ts_1","call_id":"search_1","execution":"client","arguments":{"query":"sample"}}`
	const output = `{"type":"tool_search_output","id":"local_id","call_id":"search_1","execution":"client","status":"completed","tools":[{"type":"function","name":"sample"}]}`
	const pair = call + "," + output
	s := &snapshot{origins: loadOrigins(filepath.Join(t.TempDir(), "origins"))}
	source := func(account, model string) origin {
		return s.routeOrigin(config.Route{ProviderID: account, Model: config.Model{ID: model}}, codexServer, "synthetic")
	}
	src := source("chatgpt/alpha", "target")
	check := func(o origin, items string, continuation, allowed bool) {
		t.Helper()
		var spool requestSpool
		defer spool.close()
		body := `{"input":[` + items + `],"prompt_cache_key":"same-thread"}`
		var socket *nativeRequest
		if continuation {
			socket = new(nativeRequest)
			body = body[:len(body)-1] + `,"type":"response.create","model":"alias","previous_response_id":"last"}`
		}
		err := (linkedRoute{source: o, route: config.Route{Slug: "alias"}}).body(strings.NewReader(body), &spool, socket)
		if (err == nil) != allowed {
			t.Fatalf("allowed=%v, items=%s, err=%v", allowed, items, err)
		}
		if allowed {
			raw, err := io.ReadAll(spool.reader())
			if err != nil || bytes.Contains(raw, []byte("local_id")) || !bytes.Contains(raw, []byte(`"name":"sample"`)) || !bytes.Contains(raw, []byte(`"call_id":"search_1"`)) || !bytes.Contains(raw, []byte("same-thread")) {
				t.Fatalf("incorrect search replay: %s", raw)
			}
		}
	}
	rec := originRecorder{origin: src}
	rec.observe([]byte(`{"type":"response.output_item.done","item":`+call+`}`), true)
	check(src, output, true, false)
	rec.observe([]byte(`{"type":"response.completed","response":{"status":"completed"}}`), true)
	check(src, pair, false, true)
	check(src, output, true, true)
	check(src, output, false, false)
	check(src, call, false, false)
	check(src, strings.ReplaceAll(pair, "search_1", "other"), false, false)
	check(src, strings.Replace(output, `"tools":`, `"encrypted_content":"private","tools":`, 1), true, false)
	check(source("chatgpt/beta", "target"), output, true, false)
	check(source("chatgpt/alpha", "other"), output, true, false)
}

func TestPlanToolsAndHistory(t *testing.T) {
	const input = `[{"type":"additional_tools","tools":[{"type":"function","name":"stale"}]},
		{"type":"message","role":"user","content":"call sample"},
		{"type":"function_call","call_id":"call_1","name":"sample","arguments":"{}"},
		{"type":"function_call_output","call_id":"call_1","output":"ok"}]`
	const tools = `[{"type":"function","name":"sample","parameters":{"type":"object"}},
		{"type":"custom","name":"edit","format":{"type":"text"}},
		{"type":"namespace","name":"functions","description":"existing","tools":[{"type":"function","name":"other"}]},
		{"type":"web_search"},{"type":"image_generation"}]`
	for _, req := range []string{
		`{"tools":` + tools + `,"input":` + input + `}`,
		`{"input":` + input + `,"tools":` + tools + `}`,
	} {
		var history requestSpool
		defer history.close()
		err := (linkedRoute{route: config.Route{Model: config.Model{ID: "target"}}}).body(strings.NewReader(req), &history, nil)
		if err != nil {
			t.Fatal(err)
		}
		b, err := io.ReadAll(history.reader())
		var q struct {
			Input []struct {
				Type, Role string
				CallID     string `json:"call_id"`
			}
			Tools []struct {
				Type, Name, Description string
				Parameters, Format      json.RawMessage
			}
		}
		if err != nil || json.Unmarshal(b, &q) != nil || len(q.Input) != 4 || q.Input[0].Type != "additional_tools" || q.Input[1].Role != "user" || q.Input[2].CallID != "call_1" || q.Input[3].CallID != "call_1" {
			t.Fatalf("wrong tool history: %s", b)
		}
		if len(q.Tools) != 4 || q.Tools[0].Name != "sample" || len(q.Tools[0].Parameters) == 0 || q.Tools[1].Type != "custom" || len(q.Tools[1].Format) == 0 || q.Tools[2].Description != "existing" || q.Tools[3].Type != "web_search" {
			t.Fatalf("missing or altered Codex tools: %s", b)
		}
	}
}

func TestLinkedNativeOnly(t *testing.T) {
	var n *Native
	f := setup(t, func(http.ResponseWriter, *http.Request) { t.Error("sent to third party") }, func(g *Gateway) http.Handler { n = NewNative(g); return n })
	defer n.Close()
	home := t.TempDir()
	for name, data := range map[string]string{"config.toml": "model='target'\n", "models_cache.json": `{"models":[{"slug":"target","visibility":"list","context_window":999999,"supported_reasoning_levels":[{"effort":"ultra"}]}]}`} {
		if err := os.WriteFile(filepath.Join(home, name), []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
	}
	h := integration.Home(home)
	c := mockCatalog(f.g.Config())
	const a = "chatgpt/alpha/target"
	const b = "chatgpt/beta/target"
	c.HiddenModels = map[string]bool{b: true}
	c.ModelOrder = []string{a, "target", b}
	before, err := h.Inspect(c)
	if err != nil {
		t.Fatal(err)
	}
	plan, err := h.Apply(c, before.Revision)
	if err != nil {
		t.Fatal(err)
	}
	data, _ := os.ReadFile(h.Catalog())
	var cat struct{ Models []integration.Mode }
	if json.Unmarshal(data, &cat) != nil || len(cat.Models) != 5 || cat.Models[0].Slug != a || cat.Models[0].Window == 999999 || len(cat.Models[0].Efforts) != 0 || cat.Models[2].Visibility != "hide" {
		t.Fatal("catalog identity, entitlement or visibility")
	}
	n.Set(plan)
	n.Codex = &mockCodex{routes: c.Routes, life: t.Context()}
	calls := 0
	n.official.Transport = roundTrip(func(r *http.Request) (*http.Response, error) {
		id := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer isolated-")
		route, ok := c.Routes[id+"/target"]
		if !ok || r.URL.String() != codexServer+"/responses" || r.Header.Get("ChatGPT-Account-ID") != "workspace-"+id {
			t.Error("unexpected account or destination")
			return nil, errState
		}
		if r.Header.Get("Upgrade") != "" {
			return &http.Response{StatusCode: 426, Body: http.NoBody}, nil
		}
		body, err := io.ReadAll(r.Body)
		if err != nil || int64(len(body)) != r.ContentLength {
			return nil, io.ErrUnexpectedEOF
		}
		calls++
		var q struct {
			Model         string
			Stream, Store bool
			Input         []struct{ Type, Role string }
			Tools         []struct {
				Type, Name string
				Tools      []struct{ Type, Name string }
			}
		}
		if json.Unmarshal(body, &q) != nil || q.Model != "target" || !q.Stream || q.Store || bytes.Contains(body, []byte("private")) {
			t.Errorf("invalid plan payload: %s", body)
		}
		rec := httptest.NewRecorder()
		switch calls {
		case 1:
			if route.Slug != a || len(q.Input) != 1 || q.Input[0].Role != "system" ||
				len(q.Tools) != 2 || q.Tools[0].Type != "function" || q.Tools[0].Name != "shell" ||
				q.Tools[1].Type != "namespace" || q.Tools[1].Name != "tools" {
				t.Errorf("wrong tools/role: %s", body)
			}
			// Some plan responses carry SSE with a plain or missing media type.
			rec.Header().Set("Content-Type", "text/plain; charset=utf-8")
			rec.WriteString("data: " + `{"type":"response.completed","response":{"id":"resp","model":"target","output":[{"type":"reasoning","encrypted_content":"sealed"}],"usage":{"input_tokens":4,"output_tokens":1}}}` + "\n\n")
		case 2, 3:
			if bytes.Contains(body, []byte("sealed")) != (calls == 2) {
				t.Error("opaque history crossed accounts")
			}
			rec.Header().Set("Content-Type", "application/json")
			rec.WriteString(`{"model":"target"}`)
		case 4:
			rec.WriteHeader(401)
		case 5:
			rec.WriteHeader(429)
			rec.WriteString(`{"error":{"code":"subscription_sharing_usage_limit_exceeded","message":"secret-test"}}`)
		default:
			t.Error("unexpected replay")
		}
		return rec.Result(), nil
	})
	send := func(path, body string, status int) string {
		r := f.req(body)
		r.URL.Path = plan.Prefix + path
		r.Header.Set("Authorization", "Bearer private")
		r.Header.Set("ChatGPT-Account-ID", "private")
		return f.do(t, r, status)
	}
	reply := send("/responses", `{"input":[{"type":"message","role":"system","content":"prompt"}],"model":"`+a+`","store":true,"stream":false,"metadata":"private","client_metadata":"private","tools":[{"type":"function","name":"shell"},{"type":"namespace","name":"tools"},{"type":"image_generation","name":"private"}]}`, 200)
	if !strings.Contains(reply, a) {
		t.Fatal(reply)
	}
	if q, ok := n.PlanQuota("chatgpt/alpha"); !ok || q.Model != "target" || q.Status != "available" || q.At.IsZero() || q.Primary != nil || q.Secondary != nil || q.Balance != nil {
		t.Fatal("expected a completed request without any inferred allowance")
	}
	if _, ok := n.PlanQuota("chatgpt/beta"); ok {
		t.Fatal("quota leaked to a different account")
	}
	history := `","input":[{"type":"message","role":"user","content":"hello"},{"type":"reasoning","encrypted_content":"sealed"}]}`
	send("/responses", `{"model":"`+a+history, 200)
	send("/responses", `{"model":"`+b+history, 200)
	send("/responses", `{"model":"`+a+history, 403)
	send("/responses", `{"model":"`+b+history, 429)
	send("/responses", `{"model":"`+a+`","previous_response_id":"resp","input":[]}`, 409)
	send("/responses/compact", `{"model":"`+a+history, 400)
	send("/responses", `{"model":"chatgpt/other/target","input":[]}`, 403)
	f.do(t, f.req(`{"model":"`+a+history), 400)
	stats := f.g.Stats()
	if stats.Subscription.Requests != 0 || stats.ThirdParty.Requests != 0 || stats.Providers["chatgpt/alpha"].Input != 4 || stats.Providers["chatgpt/beta"].Requests != 2 || calls != 5 {
		t.Fatal("account totals")
	}
	for id, want := range map[string]string{"chatgpt/alpha": "auth", "chatgpt/beta": "limited"} {
		q, ok := n.PlanQuota(id)
		b, _ := json.Marshal(q)
		if !ok || q.Status != want || bytes.Contains(b, []byte("secret-test")) {
			t.Fatal("incorrect or unsafe linked quota", id)
		}
	}
	n.ForgetPlanQuota("chatgpt/beta")
	if _, ok := n.PlanQuota("chatgpt/beta"); ok {
		t.Fatal("removed account retained its snapshot")
	}
	if calls != 5 {
		t.Fatal("quota reads made upstream requests")
	}
	// A failed request must count only if the inference attempt actually began.
	beforeSend := stats.Providers["chatgpt/alpha"]
	n.Codex = &mockCodex{routes: c.Routes}
	send("/responses", `{"model":"`+a+history, 403)
	if got := f.g.Stats().Providers["chatgpt/alpha"]; got != beforeSend {
		t.Fatal("counted failed authorization", got)
	}
	n.Codex = &mockCodex{routes: c.Routes, life: t.Context()}
	n.official.Transport = roundTrip(func(r *http.Request) (*http.Response, error) { return nil, io.ErrUnexpectedEOF })
	send("/responses", `{"model":"`+a+history, 502)
	if got := f.g.Stats().Providers["chatgpt/alpha"]; got.Requests != beforeSend.Requests+1 || got.Errors != beforeSend.Errors+1 || got.Inflight != 0 {
		t.Fatal("missing failed inference", got)
	}
	delete(c.Routes, b)
	send("/responses", `{"model":"`+b+history, 403)
	n.Set(integration.Plan{})
	send("/responses", `{"model":"`+a+history, 403)
	if err := h.Restore(); err != nil {
		t.Fatal(err)
	}
}
