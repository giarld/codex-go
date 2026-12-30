package proxy

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"codex-go/internal/catalog"
	"codex-go/internal/config"
	"codex-go/internal/integration"
	"github.com/klauspost/compress/zstd"
)

type roundTrip func(*http.Request) (*http.Response, error)

func (fn roundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return fn(r) }

// TestCodexClient runs only on explicit opt-in. It uses an empty home and a
// synthetic thread. Neither real login state nor provider secrets are inherited.
func TestCodexClient(t *testing.T) {
	t.Run("custom", func(t *testing.T) { testClient(t, "custom") })
	t.Run("native", func(t *testing.T) { testClient(t, "native") })
	t.Run("linked", func(t *testing.T) { t.Setenv("CODEX_GO_TEST_CATALOG", ""); testClient(t, "linked") })
	for _, scenario := range []string{"linked-subagent", "linked-subagent-v2", "linked-subagent-search", "linked-subagent-search-v2", "linked-websocket", "linked-search-recovery", "linked-fast", "linked-images", "linked-images-http"} {
		t.Run(scenario, func(t *testing.T) {
			t.Setenv("CODEX_GO_TEST_CATALOG", "")
			testClient(t, scenario)
		})
	}
	t.Run("visibility", func(t *testing.T) {
		t.Setenv("CODEX_GO_TEST_CATALOG", "")
		testClient(t, "visibility")
	})
	t.Run("order", func(t *testing.T) {
		t.Setenv("CODEX_GO_TEST_CATALOG", "")
		testClient(t, "order")
	})
	t.Run("websocket", func(t *testing.T) { testClient(t, "websocket") })
	t.Run("websocket-reconnect", func(t *testing.T) { testClient(t, "websocket-reconnect") })
	t.Run("effort", func(t *testing.T) { testClient(t, "effort") })
	t.Run("context", func(t *testing.T) {
		t.Setenv("CODEX_GO_TEST_CATALOG", "")
		testClient(t, "context")
	})
	if os.Getenv("CODEX_GO_TEST_CATALOG") != "" {
		t.Run("subagent", func(t *testing.T) { testClient(t, "subagent") })
		t.Run("images", func(t *testing.T) { testClient(t, "images") })
	}
}
func testClient(t *testing.T, scenario string) {
	linkedImages := strings.HasPrefix(scenario, "linked-images")
	linkedSpawn := strings.HasPrefix(scenario, "linked-subagent")
	recoverSearch := scenario == "linked-search-recovery"
	// Disable incremental socket reuse to force a full replay on the second user turn.
	linkedHTTP := scenario == "linked-images-http" || recoverSearch
	search := recoverSearch || strings.HasPrefix(scenario, "linked-subagent-search")
	mixed, spawn, images := scenario != "custom", scenario == "subagent" || linkedSpawn, scenario == "images" || linkedImages
	checkEffort := scenario == "effort"
	linkedFast := scenario == "linked-fast"
	linkedMultiTurn := scenario == "linked-websocket" || linkedFast || recoverSearch
	linked := scenario == "linked" || linkedSpawn || linkedMultiTurn || linkedImages
	const linkedModel = "chatgpt/alpha/target"
	checkContext := scenario == "context"
	var window int64
	reconnect := scenario == "websocket-reconnect"
	ws := scenario == "websocket" || reconnect
	var wsTurns atomic.Int32
	efforts := []string{"low", "high", "xhigh", "medium"}
	exe := os.Getenv("CODEX_GO_TEST_CLIENT")
	if exe == "" {
		t.Skip("set CODEX_GO_TEST_CLIENT to the native codex executable")
	}
	if !filepath.IsAbs(exe) {
		t.Fatal("native client path must be absolute")
	}
	var hits atomic.Int32
	var child, result, completed atomic.Bool
	var agentNamespace atomic.Value
	models := []string{"a/alias", "b/alias"}
	provider := "local-gateway"
	if mixed {
		models = []string{"gpt-6.3-astra", "b/alias", "gpt-6.3-astra"}
		provider = "openai"
	}
	if linked {
		models[1] = linkedModel
		if spawn || linkedImages {
			models[0] = linkedModel
		}
	}
	if linkedMultiTurn {
		models = []string{linkedModel, linkedModel}
		if linkedFast {
			models = append(models, linkedModel, linkedModel)
		}
	}
	if spawn || images {
		models = models[:1]
	}
	if reconnect {
		models = []string{models[0], models[0]}
	}
	if checkEffort {
		models = []string{"a/alias", "b/alias", "b/alias", "a/alias"}
	}
	if checkContext {
		models = []string{"a/alias", "a/alias"}
	}
	var native *Native
	upstream := func(w http.ResponseWriter, r *http.Request) {
		if reconnect {
			t.Error("transient handshake failure forced HTTP")
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		n := hits.Add(1)
		body, _ := io.ReadAll(r.Body)
		if r.Header.Get("Content-Encoding") == "zstd" {
			d, err := zstd.NewReader(nil, zstd.WithDecoderMaxMemory(maxBody))
			if err != nil {
				t.Error(err)
				return
			}
			defer d.Close()
			body, err = d.DecodeAll(body, nil)
			if err != nil {
				t.Error(err)
				return
			}
		}
		if checkContext {
			mockContext(t, w, r, body, n)
			return
		}
		if images && mockImageTool(t, w, r, body, n, linkedImages) {
			return
		}
		type tool struct {
			Type, Name string
			Tools      []struct{ Name string }
		}
		var req struct {
			Model       string
			Stream      bool
			ServiceTier json.RawMessage `json:"service_tier"`
			Reasoning   struct{ Effort string }
			Tools       []tool
			Input       []struct {
				Type  string
				Tools []tool
			}
		}
		official := mixed && !checkEffort && !(linked && spawn) && !linkedImages && !linkedMultiTurn && (spawn || images || n != 2)
		want := "target"
		if official {
			var meta struct {
				Reasoning   struct{ Effort string }
				ServiceTier string `json:"service_tier"`
				Tools       []struct{ Name, Type string }
				Input       []struct {
					Type      string
					Tools     json.RawMessage
					Reasoning struct{ Effort string }
				}
			}
			_ = json.Unmarshal(body, &meta)
			agent, computer := false, false
			for _, tool := range meta.Tools {
				agent = agent || strings.Contains(tool.Name, "agent")
				computer = computer || strings.Contains(tool.Name, "computer") || strings.Contains(tool.Type, "computer")
			}
			var updates []string
			for _, item := range meta.Input {
				if item.Type == "configuration_update" {
					updates = append(updates, item.Reasoning.Effort)
				}
				if item.Type == "additional_tools" {
					agent = agent || bytes.Contains(item.Tools, []byte("spawn_agent"))
					computer = computer || bytes.Contains(item.Tools, []byte("computer_use"))
				}
			}
			t.Logf("native effort=%q updates=%v tier=%q explicit agent=%v computer=%v", meta.Reasoning.Effort, updates, meta.ServiceTier, agent, computer)
			if os.Getenv("CODEX_GO_TEST_CATALOG") != "" && !images && (!spawn || n == 1) && meta.ServiceTier != "priority" {
				t.Error("Fast tier lost")
			}
			want = "gpt-6.3-astra"
		}
		if checkEffort {
			want = "gpt-6.3-astra"
		}
		if json.Unmarshal(body, &req) != nil || req.Model != want || !req.Stream {
			t.Error("bad model/transport")
		}
		if linkedFast {
			wantTier := ""
			if n == 2 || n == 3 {
				wantTier = `"priority"`
			}
			if string(req.ServiceTier) != wantTier {
				t.Errorf("linked turn %d: got service_tier %s, want %s", n, req.ServiceTier, wantTier)
			}
		}
		p := "a"
		if linked && (spawn || linkedMultiTurn || linkedImages) {
			p = "b"
		}
		if checkEffort {
			if int(n) > len(efforts) || req.Reasoning.Effort != efforts[n-1] {
				t.Errorf("unexpected third-party effort on turn %d: %q", n, req.Reasoning.Effort)
				return
			}
			p, _, _ = strings.Cut(models[n-1], "/")
			t.Logf("third-party %s received reasoning.effort=%s", p, req.Reasoning.Effort)
		}
		if !spawn && !images && !linkedMultiTurn && n == 2 {
			p = "b"
			fields := []string{"internal_chat_message_metadata_passthrough", "client_metadata", "additional_tools"}
			for _, field := range fields {
				if bytes.Contains(body, []byte(`"`+field+`"`)) {
					t.Error("private field reached third party", field)
				}
			}
			if !bytes.Contains(body, []byte("mock-reply-1")) || !bytes.Contains(body, []byte("synthetic-prompt-1")) {
				t.Error("first turn history missing")
			}
		}
		if official {
			if r.URL.Host != "chatgpt.com" || r.URL.Path != "/backend-api/codex/responses" || r.Header.Get("Authorization") != "Bearer fake-native-only" {
				t.Error("official destination/credential")
			}
			if scenario == "native" && n == 3 && !bytes.Contains(body, []byte("mock-reply-2")) {
				t.Error("second turn history missing")
			}
		} else if linkedHTTP {
			checkIsolated(t, r)
		} else if r.URL.Path != "/"+p+"/v1/responses" || r.Header.Get("Authorization") != "Bearer secret-"+p {
			t.Error("wrong provider")
		}
		w.Header().Set("Content-Type", "text/event-stream")
		if recoverSearch {
			switch n {
			case 1:
				emitSearch(w, oldSearch)
				return
			case 2:
				if !bytes.Contains(body, []byte(`"tool_search_output"`)) {
					t.Error("missing verified tool result")
				}
			case 3:
				if !bytes.Contains(body, []byte(omittedSearchNotice)) || bytes.Contains(body, []byte("private-call")) ||
					!bytes.Contains(body, []byte("synthetic-prompt-2")) || !bytes.Contains(body, []byte("mock-reply-2")) {
					t.Error("full replay must keep visible history without the stale search")
				}
			}
		}
		if spawn {
			if search && n == 1 {
				if !bytes.Contains(body, []byte(`"tool_search"`)) || !strings.HasSuffix(scenario, "-v2") && bytes.Contains(body, []byte(`"spawn_agent"`)) {
					t.Error("expected deferred agent tools")
				}
				mockToolSearch(w)
				return
			}
			// Respond in the namespace and argument format advertised by this client.
			namespace := "collaboration"
			if linked {
				namespace = ""
				for _, item := range req.Input {
					if item.Type == "tool_search_output" {
						req.Tools = append(req.Tools, item.Tools...)
					}
				}
				for _, ns := range req.Tools {
					var spawnTool, waitTool bool
					for _, f := range ns.Tools {
						spawnTool = spawnTool || f.Name == "spawn_agent"
						waitTool = waitTool || f.Name == "wait_agent"
					}
					if spawnTool && waitTool {
						namespace = ns.Name
						break
					}
				}
			}
			if n == 1 || search && n == 2 {
				if namespace == "" {
					t.Error("missing linked agent tools")
					return
				}
				args := map[string]any{"message": "synthetic-child-only"}
				if namespace == "collaboration" {
					args["task_name"] = "mockchild"
					args["fork_turns"] = "none"
				}
				t.Logf("mock call %s.spawn_agent", namespace)
				agentNamespace.Store(namespace)
				mockAgentCall(w, "test", namespace, "spawn_agent", args)
				return
			}
			isChild := bytes.Contains(body, []byte("synthetic-child-only")) && !bytes.Contains(body, []byte("call_test"))
			if isChild {
				child.Store(true)
			}
			var messages struct {
				Input []struct {
					CallID string `json:"call_id"`
					Output json.RawMessage
				}
			}
			_ = json.Unmarshal(body, &messages)
			var agentID string
			for _, item := range messages.Input {
				if item.CallID == "call_test" && len(item.Output) > 0 {
					var output string
					var agent struct {
						ID string `json:"agent_id"`
					}
					if json.Unmarshal(item.Output, &output) == nil && json.Unmarshal([]byte(output), &agent) == nil {
						agentID = agent.ID
					}
					result.Store(agentID != "" || bytes.Contains(item.Output, []byte("/root/mockchild")))
				}
				if item.CallID == "call_wait" && len(item.Output) > 0 {
					t.Log("received wait_agent result")
					completed.Store(bytes.Contains(item.Output, []byte("mock-reply-")))
				}
			}
			if !isChild && bytes.Contains(body, []byte("call_wait")) && bytes.Contains(body, []byte("mock-reply-")) {
				completed.Store(true)
			}
			if !isChild && result.Load() && !bytes.Contains(body, []byte("call_wait")) {
				// Incremental requests can omit the previous discovery result.
				namespace = agentNamespace.Load().(string)
				args := map[string]any{"timeout_ms": 10000}
				if namespace != "collaboration" {
					args["targets"] = []string{agentID}
				}
				mockAgentCall(w, "wait", namespace, "wait_agent", args)
				return
			}
		}
		fmt.Fprintf(w, `data: {"type":"response.created","response":{"id":"resp_%[1]d","model":"target","status":"in_progress"}}

data: {"type":"response.output_item.added","output_index":0,"item":{"type":"message","id":"msg_%[1]d","role":"assistant","content":[]}}

data: {"type":"response.output_text.delta","output_index":0,"content_index":0,"item_id":"msg_%[1]d","delta":"mock-reply-%[1]d"}

data: {"type":"response.output_item.done","output_index":0,"item":{"type":"message","id":"msg_%[1]d","role":"assistant","content":[{"type":"output_text","text":"mock-reply-%[1]d"}]}}

data: {"type":"response.completed","response":{"id":"resp_%[1]d","model":"target","status":"completed","output":[],"usage":{"input_tokens":10,"output_tokens":5,"total_tokens":15}}}

`, n)
	}
	f := setup(t, upstream, func(g *Gateway) http.Handler {
		if !mixed {
			return g
		}
		native = NewNative(g)
		t.Cleanup(native.Close)
		var socket roundTrip
		if ws {
			socket = mockCodexSocket(t, &wsTurns, &hits, reconnect)
		}
		native.official.Transport = roundTrip(func(r *http.Request) (*http.Response, error) {
			if r.Header.Get("Upgrade") != "" {
				if !ws {
					rec := httptest.NewRecorder()
					rec.WriteHeader(http.StatusUpgradeRequired)
					return rec.Result(), nil
				}
				return socket(r)
			}
			rec := httptest.NewRecorder()
			upstream(rec, r)
			return rec.Result(), nil
		})
		return native
	})
	home := t.TempDir()
	if scenario == "visibility" || scenario == "order" {
		file := f.g.Config().File
		if scenario == "visibility" {
			file.HiddenModels = map[string]bool{"gpt-6.3-astra": true, "b/alias": true}
		} else {
			file.ModelOrder = []string{"b/alias", "gpt-6.3-astra", "a/alias"}
		}
		if err := f.g.Save(file, f.g.Config().Revision); err != nil {
			t.Fatal(err)
		}
	}
	if checkEffort || checkContext {
		// Same upstream ID across two different providers, with a local
		// alias and no manually configured effort list, as after discovery.
		source := strings.ReplaceAll(f.source, "id='target'", "id='gpt-6.3-astra'")
		if err := os.WriteFile(f.path, []byte(source), 0600); err != nil {
			t.Fatal(err)
		}
		if err := f.g.Reload(); err != nil {
			t.Fatal(err)
		}
	}
	file := filepath.Join(home, "catalog.json")
	if _, err := catalog.Refresh(file, f.g.active.Load().cfg); err != nil {
		t.Fatal(err)
	}
	cfg := fmt.Sprintf(`model = "a/alias"
model_provider = "local-gateway"
model_catalog_json = '%s'
web_search = "disabled"
check_for_update_on_startup = false
[analytics]
enabled = false
[model_providers.local-gateway]
name = "Local test"
base_url = "%s/v1"
wire_api = "responses"
requires_openai_auth = false
supports_websockets = false
env_key = "CODEX_GO_TOKEN"
request_max_retries = 0
stream_max_retries = 0
`, file, f.url)
	if mixed {
		cfg = "model = 'gpt-6.3-astra'\nmodel_provider = 'openai'\nweb_search = 'disabled'\ncheck_for_update_on_startup = false\n[analytics]\nenabled = false\n"
	}
	if images {
		cfg += "[features]\nimage_generation = true\ndefer_image_generation = false\n"
	}
	if linkedSpawn && strings.HasSuffix(scenario, "-v2") {
		cfg += "[features]\nmulti_agent_v2 = true\n"
	}
	if images || ws || linked {
		// The API-key test profile doesn't register the subscription image tool.
		// This entire profile is synthetic and scoped to t.TempDir().
		cfg = "cli_auth_credentials_store = 'file'\nchatgpt_base_url = '" + f.url + "/mock-chatgpt'\n" + cfg
		sample := fmt.Sprintf(`{"auth_mode":"chatgpt","tokens":{"id_token":"test.e30.test","access_token":"fake-native-only","refresh_token":"unused-test","account_id":"mock-account"},"last_refresh":%q}`, time.Now().UTC().Format(time.RFC3339))
		if err := os.WriteFile(filepath.Join(home, "auth.json"), []byte(sample), 0600); err != nil {
			t.Fatal(err)
		}
	} else {
		cfg = "cli_auth_credentials_store = 'ephemeral'\n" + cfg
	}
	if err := os.WriteFile(filepath.Join(home, "config.toml"), []byte(cfg), 0600); err != nil {
		t.Fatal(err)
	}
	wantDefault := "medium"
	if mixed {
		r := config.Route{Slug: "gpt-6.3-astra", Model: config.Model{DisplayName: "Native test", Efforts: []string{"low", "medium", "high", "xhigh", "ultra", "persistent"}, Default: "medium"}}
		if checkContext {
			r.Model.Window = 272000
		}
		b, _ := catalog.Render(&config.Config{Routes: map[string]config.Route{r.Slug: r}})
		if file := os.Getenv("CODEX_GO_TEST_CATALOG"); file != "" {
			raw, err := os.ReadFile(file)
			if err != nil {
				t.Fatal(err)
			}
			var onlyModels struct {
				Models []json.RawMessage `json:"models"`
			}
			if err = json.Unmarshal(raw, &onlyModels); err != nil {
				t.Fatal(err)
			}
			b, err = json.Marshal(onlyModels)
			if err != nil {
				t.Fatal(err)
			}
		}
		if err := os.WriteFile(filepath.Join(home, "models_cache.json"), b, 0600); err != nil {
			t.Fatal(err)
		}
		catalogConfig := f.g.Config()
		if linked {
			catalogConfig = mockCatalog(catalogConfig)
			route := catalogConfig.Routes[linkedModel]
			route.Model.SearchTool = search
			route.Model.Image = linkedImages
			route.Model.Fast = linkedFast
			route.Model.Window = 500000
			if linkedMultiTurn {
				route.Model.Window = 272000
				route.Model.ExperimentalContext = true
			}
			route.Model.MaxWindow = 872000
			route.Model.EffectiveWindowPercent = 95
			catalogConfig.Routes[linkedModel] = route
			native.Codex = &mockCodex{routes: catalogConfig.Routes, life: t.Context()}
			prior := native.official.Transport
			linkedSocket := mockLinkedSocket(t, upstream, &wsTurns)
			native.official.Transport = roundTrip(func(r *http.Request) (*http.Response, error) {
				if linkedImages && strings.Contains(r.URL.Path, "/images/") {
					return prior.RoundTrip(r)
				}
				if r.Header.Get("Authorization") == "Bearer isolated-chatgpt/alpha" {
					if linkedHTTP {
						checkIsolated(t, r)
						return prior.RoundTrip(r)
					}
					if r.Header.Get("Upgrade") == "" {
						t.Error("unexpected HTTP instead of linked WebSocket")
						return nil, http.ErrNotSupported
					}
					return linkedSocket(r)
				}
				return prior.RoundTrip(r)
			})
		}
		preview, err := integration.Home(home).Inspect(catalogConfig)
		if err != nil {
			t.Fatal(err)
		}
		// Bundled catalogs may declare a different default than the synthetic
		// fixture. The aliases should inherit the exact native declaration.
		if checkEffort && os.Getenv("CODEX_GO_TEST_CATALOG") != "" {
			for _, model := range preview.Official {
				if model.Slug == r.Slug && model.Default != "" {
					wantDefault = model.Default
				}
			}
		}
		plan, err := integration.Home(home).Apply(catalogConfig, preview.Revision)
		if err != nil {
			t.Fatal(err)
		}
		native.Set(plan)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 40*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, exe, "app-server")
	cmd.Dir = home
	cmd.Env = []string{"HOME=" + home, "USERPROFILE=" + home, "CODEX_HOME=" + home, "CODEX_GO_TOKEN=" + token, "NO_PROXY=127.0.0.1,localhost", "HTTPS_PROXY=http://127.0.0.1:1", "HTTP_PROXY=http://127.0.0.1:1"}
	for _, k := range []string{"PATH", "SystemRoot", "TEMP", "TMP", "ComSpec", "PATHEXT", "WINDIR"} {
		cmd.Env = append(cmd.Env, k+"="+os.Getenv(k))
	}
	in, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err = cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() {
		in.Close()
		cancel()
		_ = cmd.Wait()
		if t.Failed() {
			t.Logf("client stderr: %.1800s", stderr.String())
		}
	}()
	scan := bufio.NewScanner(out)
	scan.Buffer(make([]byte, 4096), 8<<20)
	enc := json.NewEncoder(in)
	type obj = map[string]any
	send := func(id int, method string, params obj) {
		m := obj{"method": method, "params": params}
		if id > 0 {
			m["id"] = id
		}
		if err := enc.Encode(m); err != nil {
			t.Fatal(err)
		}
	}
	receive := func(id int) json.RawMessage {
		t.Helper()
		for scan.Scan() {
			var m struct {
				ID                    int
				Method                string
				Result, Error, Params json.RawMessage
			}
			if err := json.Unmarshal(scan.Bytes(), &m); err != nil {
				t.Fatal(err)
			}
			if len(m.Error) > 0 {
				t.Fatalf("RPC %d failed: %.500s", m.ID, m.Error)
			}
			if m.Method == "error" {
				t.Fatalf("turn error: %.500s", m.Params)
			}
			if (checkContext || scenario == "linked" || linkedMultiTurn) && m.Method == "thread/tokenUsage/updated" {
				var event struct {
					TokenUsage struct{ ModelContextWindow int64 }
				}
				if err := json.Unmarshal(m.Params, &event); err != nil {
					t.Fatal(err)
				}
				window = event.TokenUsage.ModelContextWindow
				t.Log("client context window", window)
			}
			if id == 0 && m.Method == "turn/completed" {
				return m.Params
			}
			if id > 0 && m.ID == id {
				return m.Result
			}
		}
		t.Fatalf("RPC %d: %v / %v", id, scan.Err(), ctx.Err())
		return nil
	}
	send(1, "initialize", obj{"clientInfo": obj{"name": "codex_go_test", "version": "0.2.1"}})
	receive(1)
	send(0, "initialized", obj{})
	if mixed && !images && !ws && !linked {
		send(10, "account/login/start", obj{"type": "apiKey", "apiKey": "fake-native-only"})
		receive(10)
	}
	send(2, "model/list", obj{})
	list := receive(2)
	if linked && (!bytes.Contains(list, []byte(linkedModel)) || !bytes.Contains(list, []byte("chatgpt/beta/target"))) {
		t.Fatal("linked models missing")
	}
	if scenario == "order" {
		var result struct{ Data []struct{ ID string } }
		if json.Unmarshal(list, &result) != nil || len(result.Data) != 3 {
			t.Fatalf("unexpected model list: %.500s", list)
		}
		for i, id := range f.g.Config().ModelOrder {
			if result.Data[i].ID != id {
				t.Errorf("model/list[%d] = %s, want %s", i, result.Data[i].ID, id)
			}
		}
	}
	if scenario == "visibility" {
		var visible struct{ Data []struct{ ID string } }
		if json.Unmarshal(list, &visible) != nil || len(visible.Data) != 1 || visible.Data[0].ID != "a/alias" {
			t.Fatalf("unexpected visible models: %.500s", list)
		}
		// Hidden models remain addressable by ID for existing conversations.
		send(11, "model/list", obj{"includeHidden": true})
		list = receive(11)
	}
	if !bytes.Contains(list, []byte("a/alias")) || !bytes.Contains(list, []byte("b/alias")) {
		t.Fatalf("catalog missing: %.400s", list)
	}
	t.Log("model/list returned both aliases")
	if checkEffort {
		var response struct {
			Data []struct {
				ID                        string
				DefaultReasoningEffort    string
				SupportedReasoningEfforts []struct{ ReasoningEffort string }
			}
		}
		if err := json.Unmarshal(list, &response); err != nil {
			t.Fatal(err)
		}
		seen := 0
		for _, m := range response.Data {
			if m.ID != "a/alias" && m.ID != "b/alias" {
				continue
			}
			seen++
			levels := map[string]bool{}
			for _, v := range m.SupportedReasoningEfforts {
				levels[v.ReasoningEffort] = true
			}
			t.Logf("%s default=%s options=%v", m.ID, m.DefaultReasoningEffort, levels)
			if m.DefaultReasoningEffort != wantDefault {
				t.Errorf("%s: default effort %q, want %q", m.ID, m.DefaultReasoningEffort, wantDefault)
			}
			for _, effort := range efforts {
				if !levels[effort] {
					t.Errorf("model/list missing %s for %s", effort, m.ID)
				}
			}
		}
		if seen != 2 {
			t.Fatalf("missing aliases in model/list: %d", seen)
		}
	}
	if mixed && !bytes.Contains(list, []byte(models[0])) {
		t.Fatal("missing official slug")
	}
	if mixed {
		for _, v := range []string{"ultra", "persistent", "priority", "ultrafast"} {
			t.Logf("model/list includes %s = %v", v, bytes.Contains(list, []byte(`"`+v+`"`)))
		}
	}
	send(3, "thread/start", obj{"ephemeral": !images, "model": models[0], "modelProvider": provider, "sandbox": "read-only", "approvalPolicy": "never", "cwd": home})
	var created struct{ Thread struct{ ID string } }
	if json.Unmarshal(receive(3), &created) != nil || created.Thread.ID == "" {
		t.Fatal("missing thread id")
	}
	for i, p := range models {
		if recoverSearch && i == 1 {
			// Lose the proof between user turns, as in an old, busy gateway.
			l, ok := native.linkedRoute(f.g.active.Load(), linkedModel)
			if !ok || !l.source.knows("search", "tool_search_call", "private-call") {
				t.Fatal("first turn did not record the search")
			}
			var newer []fingerprint
			for j := range maxOrigins {
				newer = append(newer, l.source.tag("search", "tool_search_call", fmt.Sprint(j)))
			}
			l.source.proofs.remember(newer)
		}
		turn := obj{"threadId": created.Thread.ID, "model": p, "input": []obj{{"type": "text", "text": fmt.Sprintf("synthetic-prompt-%d", i+1)}}}
		if linkedFast {
			// Start at standard speed, opt in, inherit, then switch back.
			switch i {
			case 1:
				turn["serviceTier"] = "priority"
			case 3:
				turn["serviceTier"] = "default"
			}
		} else if checkEffort {
			turn["effort"] = efforts[i]
		} else if mixed && !images && os.Getenv("CODEX_GO_TEST_CATALOG") != "" {
			turn["effort"] = []string{"ultra", "medium", "persistent"}[i]
			if i != 1 {
				turn["serviceTier"] = "priority"
			}
		}
		window = 0
		send(i+4, "turn/start", turn)
		receive(i + 4)
		var done struct{ Turn struct{ Status string } }
		raw := receive(0)
		for spawn {
			var event struct {
				ThreadID string `json:"threadId"`
			}
			if json.Unmarshal(raw, &event) != nil || event.ThreadID == created.Thread.ID || event.ThreadID == "" {
				break
			}
			raw = receive(0)
		}
		if json.Unmarshal(raw, &done) != nil || done.Turn.Status != "completed" {
			t.Fatalf("turn %d: %.500s", i+1, raw)
		}
		if scenario == "linked" && p == linkedModel && window != 475000 {
			t.Fatalf("linked model usable context = %d, want 95%% of 500000", window)
		}
		if linkedMultiTurn && window != 258400 {
			t.Fatalf("linked model usable context = %d, want 95%% of 272000", window)
		}
		t.Log("completed turn", i+1, p)
	}
	if linked && !linkedHTTP && wsTurns.Load() == 0 {
		t.Error("linked model did not use WebSocket")
	}
	if ws && wsTurns.Load() == 0 {
		t.Error("no subscription request used WebSocket")
	}
	if spawn {
		if !child.Load() || !result.Load() || !completed.Load() {
			t.Errorf("child request=%v spawn result=%v completion=%v", child.Load(), result.Load(), completed.Load())
		}
	} else if checkContext {
		if window != 258400 || hits.Load() != 3 {
			t.Fatalf("expected 95%% of 272000 and two responses with one compact request, got window=%d requests=%d", window, hits.Load())
		}
	} else if images {
		if linkedImages {
			stats := f.g.Stats()
			if stats.Subscription.Requests != 0 || stats.ThirdParty.Requests != 0 || stats.Providers["chatgpt/alpha"].Requests != 5 || stats.Providers["chatgpt/alpha"].Errors != 0 {
				t.Fatalf("linked image usage: %+v", stats)
			}
		}
		if hits.Load() != 5 {
			t.Fatalf("expected 3 Responses and 2 Images calls, got %d", hits.Load())
		}
	} else if recoverSearch {
		if hits.Load() != 3 {
			t.Fatalf("unexpected request count after recovery: %d", hits.Load())
		}
	} else if int(hits.Load()) != len(models) {
		t.Fatalf("unexpected upstream count %d", hits.Load())
	}
}

func mockToolSearch(w http.ResponseWriter) {
	const item = `{"type":"tool_search_call","id":"ts_1","call_id":"call_search","execution":"client","arguments":{"query":"spawn_agent wait_agent","limit":8}}`
	emitSearch(w, item)
}

func emitSearch(w http.ResponseWriter, item string) {
	fmt.Fprint(w, "data: "+`{"type":"response.created","response":{"id":"resp_search","status":"in_progress"}}`+"\n\n")
	for _, kind := range []string{"added", "done"} {
		fmt.Fprintf(w, "data: "+`{"type":"response.output_item.%s","output_index":0,"item":%s}`+"\n\n", kind, item)
	}
	fmt.Fprintf(w, "data: "+`{"type":"response.completed","response":{"id":"resp_search","status":"completed","output":[%s]}}`+"\n\n", item)
}

func mockAgentCall(w http.ResponseWriter, id, ns, name string, args map[string]any) {
	event := func(data map[string]any) {
		b, _ := json.Marshal(data)
		fmt.Fprintf(w, "data: %s\n\n", b)
	}
	event(map[string]any{"type": "response.created", "response": map[string]string{"id": "resp_" + id, "status": "in_progress"}})
	item := map[string]string{"type": "function_call", "id": "fc_" + id, "call_id": "call_" + id, "namespace": ns, "name": name, "arguments": ""}
	event(map[string]any{"type": "response.output_item.added", "output_index": 0, "item": item})
	b, _ := json.Marshal(args)
	item["arguments"] = string(b)
	event(map[string]any{"type": "response.output_item.done", "output_index": 0, "item": item})
	event(map[string]any{"type": "response.completed", "response": map[string]any{"id": "resp_" + id, "status": "completed", "output": []any{}}})
}

// Simulate a long reply and check both the compaction request and the next turn.
func mockContext(t *testing.T, w http.ResponseWriter, r *http.Request, body []byte, n int32) {
	t.Helper()
	var req struct {
		Model string
		Input []struct{ Type string }
	}
	if json.Unmarshal(body, &req) != nil || req.Model != "gpt-6.3-astra" || r.Header.Get("Authorization") != "Bearer secret-a" {
		t.Error("incorrect model or credential for context test")
	}
	const marker = "synthetic-long-reply"
	if n == 2 {
		if !bytes.Contains(body, []byte(marker)) {
			t.Error("long reply missing from compaction input")
		}
		const item = `{"type":"compaction","id":"cp_test","encrypted_content":"mock-checkpoint"}`
		if r.URL.Path == "/a/v1/responses/compact" {
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprintf(w, `{"id":"cmp_test","object":"response.compaction","output":[%s]}`, item)
			return
		}
		if r.URL.Path != "/a/v1/responses" || len(req.Input) == 0 || req.Input[len(req.Input)-1].Type != "compaction_trigger" {
			t.Error("expected a compaction trigger before the second turn")
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprintf(w, `data: {"type":"response.created","response":{"id":"resp_c","status":"in_progress"}}

data: {"type":"response.output_item.done","output_index":0,"item":%[1]s}

data: {"type":"response.completed","response":{"id":"resp_c","status":"completed","output":[%[1]s]}}

`, item)
		return
	}
	if r.URL.Path != "/a/v1/responses" || n > 3 || (n == 3 && (!bytes.Contains(body, []byte("mock-checkpoint")) || bytes.Contains(body, []byte(marker)))) {
		t.Error("unexpected request or missing compacted history")
	}
	reply, input, output := "ok", 1990, 10
	if n == 1 {
		reply, input, output = marker+strings.Repeat(" x", 240000), 10000, 240000
	}
	w.Header().Set("Content-Type", "text/event-stream")
	fmt.Fprintf(w, `data: {"type":"response.created","response":{"id":"resp_%[1]d","status":"in_progress"}}

data: {"type":"response.output_item.done","output_index":0,"item":{"type":"message","id":"msg_%[1]d","role":"assistant","content":[{"type":"output_text","text":"%[2]s"}]}}

data: {"type":"response.completed","response":{"id":"resp_%[1]d","status":"completed","output":[],"usage":{"input_tokens":%[3]d,"output_tokens":%[4]d,"total_tokens":%[5]d}}}

`, n, reply, input, output, input+output)
}

func TestOfficialDirectOnly(t *testing.T) {
	f := setup(t, func(w http.ResponseWriter, r *http.Request) { t.Error("official request reached a third party") })
	for _, model := range []string{"gpt-6.3-astra", "openai/gpt-6.3-astra", "chatgpt/gpt-6.3-astra", "target"} {
		f.do(t, f.req(`{"model":"`+model+`"}`), 400)
	}
	r := f.req(`{"model":"a/alias"}`)
	r.Header.Set("Authorization", "Bearer mock-official")
	f.do(t, r, 401)
	for _, r := range f.g.active.Load().cfg.Sorted() {
		if !strings.HasPrefix(r.Slug, r.ProviderID+"/") {
			t.Fatal("bare model published")
		}
	}
}
