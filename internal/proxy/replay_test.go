package proxy

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"reflect"
	"strings"
	"testing"
)

func TestReplayVariants(t *testing.T) {
	const prefix = `{"model":"a/alias","input":[{"type":"message","role":"user","content":"task"},`
	for _, tc := range []struct{ name, input, want string }{
		{"automation", `{"type":"function_call_output","namespace":"agent","name":"automation_run","id":"private","output":"run context","internal_chat_message_metadata_passthrough":{"x":"private"}}`, `{"type":"message","role":"user","content":"[agent.automation_run]\nrun context"}`},
		{"encrypted_call", `{"type":"function_call","encrypted_content":"private","id":"private","name":"run","arguments":"{}","call_id":"a"},{"type":"function_call_output","call_id":"a","output":"ok"}`, `{"type":"function_call","name":"run","arguments":"{}","call_id":"a"},{"type":"function_call_output","call_id":"a","output":"ok"}`},
		{"assistant_text", `{"type":"message","role":"assistant","id":"private","phase":"commentary","encrypted_content":"private","content":[{"type":"output_text","text":"done"}],"internal_chat_message_metadata_passthrough":{"x":"private"}}`, `{"type":"message","role":"assistant","phase":"commentary","content":[{"type":"output_text","text":"done"}]}`},
		{"custom_call", `{"type":"custom_tool_call","call_id":"a","id":"private","encrypted_content":"private","name":"exec","input":"run()"},{"type":"custom_tool_call_output","call_id":"a","output":"ok"}`, `{"type":"custom_tool_call","call_id":"a","name":"exec","input":"run()"},{"type":"custom_tool_call_output","call_id":"a","output":"ok"}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := setup(t, func(w http.ResponseWriter, r *http.Request) {
				b, _ := io.ReadAll(r.Body)
				var got, want any
				expected := strings.Replace(prefix, "a/alias", "target", 1) + tc.want + "]}"
				if json.Unmarshal(b, &got) != nil || json.Unmarshal([]byte(expected), &want) != nil || !reflect.DeepEqual(got, want) {
					t.Errorf("unexpected body %s", b)
				}
				fmt.Fprint(w, "{}")
			})
			f.do(t, f.req(prefix+tc.input+"]}"), 200)
		})
	}
}

func TestWebSearchReplay(t *testing.T) {
	// A hosted search is interleaved with encrypted reasoning and ordinary
	// tool pairs. The next call and result must survive in their original order.
	var input, want []string
	keep := func(item string) {
		input = append(input, item)
		want = append(want, item)
	}
	pair := func(i int) {
		keep(fmt.Sprintf(`{"type":"function_call","call_id":"c%d","name":"run","arguments":"{}"}`, i))
		keep(fmt.Sprintf(`{"type":"function_call_output","call_id":"c%d","output":"ok"}`, i))
	}
	keep(`{"type":"message","role":"user","content":[{"type":"input_text","text":"task"}]}`)
	for i := 0; i < 11; i++ {
		pair(i)
		if i < 9 {
			keep(`{"type":"message","role":"assistant","content":"progress"}`)
		}
		if i%3 == 0 {
			input = append(input, `{"type":"reasoning","encrypted_content":"private"}`)
		}
	}
	// input[36]
	input = append(input, `{"type":"web_search_call","status":"completed","id":"private","action":{"type":"search","query":"private"},"encrypted_content":"private","internal_chat_message_metadata_passthrough":{"x":"private"}}`)
	pair(11)
	keep(`{"type":"message","role":"assistant","content":"visible answer"}`)
	keep(`{"type":"message","role":"user","content":"continue"}`)
	f := setup(t, func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		if string(b) != `{"model":"target","tools":[{"type":"web_search"}],"input":[`+strings.Join(want, ",")+"]}" {
			t.Error("expected only visible messages, paired calls and the current tool declaration")
		}
		fmt.Fprint(w, "{}")
	})
	f.do(t, f.req(`{"model":"a/alias","tools":[{"type":"web_search"}],"input":[`+strings.Join(input, ",")+"]}"), 200)
}

func TestVisibleHistoryAfterCompaction(t *testing.T) {
	// Reproduce a resumed thread with a tool inventory, automation context,
	// a checkpoint at input[36], then assistant messages and three tool pairs.
	input := []string{`{"type":"additional_tools","id":"private","tools":[]}`}
	var want []string
	keep := func(s string) {
		input = append(input, s)
		want = append(want, s)
	}
	for i := range 34 {
		role := "user"
		if i < 6 {
			role = "developer"
		}
		keep(fmt.Sprintf(`{"type":"message","role":"%s","content":[{"type":"input_text","text":"visible %d"}]}`, role, i))
	}
	input = append(input, `{"type":"function_call_output","namespace":"agent","name":"automation_run","output":"context"}`)
	want = append(want, `{"content":"[agent.automation_run]\ncontext","role":"user","type":"message"}`)
	input = append(input, `{"type":"compaction","id":"private","encrypted_content":"private","internal_chat_message_metadata_passthrough":{"x":"private"},"summary":"private"}`)
	want = append(want, "") // The gateway must supply a fixed notice here.
	for i := range 3 {
		keep(`{"type":"message","role":"assistant","content":"working"}`)
		keep(fmt.Sprintf(`{"type":"custom_tool_call","call_id":"c%d","name":"run","input":"run()"}`, i))
		keep(fmt.Sprintf(`{"type":"custom_tool_call_output","call_id":"c%d","output":"ok"}`, i))
		keep(`{"type":"message","role":"assistant","content":"done"}`)
	}
	keep(`{"type":"message","role":"user","content":"retry"}`)
	f := setup(t, func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		var req struct{ Input []json.RawMessage }
		if json.Unmarshal(b, &req) != nil || len(req.Input) != len(want) || strings.Contains(string(b), "private") {
			t.Error("lost visible history or exposed private state")
			return
		}
		for i, expected := range want {
			if expected == "" {
				var notice struct{ Type, Role, Content string }
				if json.Unmarshal(req.Input[i], &notice) != nil || notice.Type != "message" || notice.Role != "developer" || !strings.Contains(notice.Content, "缺失") {
					t.Error("missing context notice")
				}
			} else if string(req.Input[i]) != expected {
				t.Errorf("unexpected input[%d]", i)
			}
		}
		fmt.Fprint(w, "{}")
	})
	f.do(t, f.req(`{"input":[`+strings.Join(input, ",")+`],"model":"a/alias","tools":[]}`), 200)
}

func TestLongToolReplay(t *testing.T) {
	const pairs = 132 // User message and 132 triples put the next item at input[397].
	f := setup(t, func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		var req struct {
			Input []struct {
				Type   string
				CallID string `json:"call_id"`
			}
		}
		if json.Unmarshal(b, &req) != nil || len(req.Input) != 1+2*pairs+2 || strings.Contains(string(b), "private") {
			t.Error("lost history or leaked encrypted data")
			return
		}
		for i := 1; i < len(req.Input); i += 2 {
			call, result := req.Input[i], req.Input[i+1]
			want := "function_call"
			if i == 1+2*pairs {
				want = "custom_tool_call"
			}
			if call.Type != want || result.Type != want+"_output" || call.CallID == "" || call.CallID != result.CallID {
				t.Error("broken tool pair")
			}
		}
		fmt.Fprint(w, "{}")
	})
	var body strings.Builder
	body.WriteString(`{"model":"a/alias","input":[{"type":"message","role":"user","content":"task"}`)
	for i := 1; i <= pairs; i++ {
		extra := ""
		if i == pairs {
			extra = `,"encrypted_content":"private"`
		}
		fmt.Fprintf(&body, `,{"type":"reasoning","encrypted_content":"private"},{"type":"function_call","name":"run","arguments":"{}","call_id":"c%d"%s},{"type":"function_call_output","call_id":"c%d","output":"ok"}`, i, extra, i)
	}
	blocked := f.do(t, f.req(body.String()+`,{"type":"compaction","call_id":"unexpected","encrypted_content":"private"}]}`), 409)
	if !strings.Contains(blocked, "input[397] compaction") || strings.Contains(blocked, "private") {
		t.Error(blocked)
	}
	body.WriteString(`,{"type":"custom_tool_call","call_id":"last","name":"exec","input":"run()","encrypted_content":"private"},{"type":"custom_tool_call_output","call_id":"last","output":"done"}]}`)
	f.do(t, f.req(body.String()), 200)
}

func TestGatewayStateDetails(t *testing.T) {
	f := setup(t, func(w http.ResponseWriter, r *http.Request) { t.Error("unexpected upstream request") })
	for _, tc := range []struct{ item, reason string }{
		{`{"type":"function_call_output","namespace":"other","name":"automation_run","output":"private"}`, "call_id"},
		{`{"type":"function_call_output","call_id":"private","output":"private"}`, "call_id"},
		{`{"type":"function_call","call_id":"private","encrypted_content":"private"}`, "arguments"},
		{`{"type":"function_call","call_id":"x","name":"run","arguments":"{}","encrypted_function_args":["private"]}`, "encrypted_function_args"},
		{`{"type":"message","encrypted_content":"private"}`, "encrypted_content"},
		{`{"type":"message","role":"assistant","content":[],"encrypted_content":"private"}`, "message"},
		{`{"type":"message","role":"assistant","content":[{"type":"output_text","text":"  "}],"encrypted_content":"private"}`, "message"},
		{`{"type":"message","role":"assistant","content":[{"type":"output_text","text":"ok"},{"encrypted_content":"private"}],"encrypted_content":"private"}`, "content[1]"},
		{`{"type":"custom_tool_call","name":"exec","call_id":"x","encrypted_content":"private"}`, "custom_tool_call"},
		{`{"type":"custom_tool_call","name":"exec","input":"run()","encrypted_content":"private"}`, "call_id"},
		{`{"type":"compaction","encrypted_content":"private"}`, "compaction"},
		{`{"type":"compaction","encrypted_content":"private"},{"type":"message","role":"user","content":[{"type":"input_text","text":" "}]}`, "缺少可回放的用户消息"},
		{`{"type":"compaction","encrypted_content":"private"},{"type":"function_call_output","namespace":"agent","name":"automation_run","output":"private"}`, "缺少可回放的用户消息"},
		{`{"type":"compaction","encrypted_content":" "},{"type":"message","role":"user","content":"retry"}`, "不完整"},
		{`{"type":"context_compaction","encrypted_content":"private"}`, "context_compaction"},
		{`{"type":"web_search_call","encrypted_content":"private"}`, "缺少可回放的用户消息"},
		{`{"type":"web_search_call","id":"private"},{"type":"message","role":"user","content":[]}`, "缺少可回放的用户消息"},
		{`{"type":"web_search_call","encrypted_content":"private","status":"in_progress"},{"type":"message","role":"user","content":"continue"}`, "状态未结束"},
		{`{"type":"web_search_call","encrypted_content":"private","call_id":"private"}`, "call_id"},
		{`{"type":"tool_search_call","encrypted_content":"private"},{"type":"message","role":"user","content":"continue"}`, "tool_search_call"},
		{`{"type":"private","encrypted_content":"private"}`, "encrypted_content"},
		{`{"type":"compaction"}`, "compaction"},
	} {
		b := f.do(t, f.req(`{"model":"a/alias","input":[`+tc.item+`]}`), 409)
		if !strings.Contains(b, "codex-go") || !strings.Contains(b, "input[0]") || !strings.Contains(b, tc.reason) || strings.Contains(b, "private") {
			t.Error(b)
		}
	}
	const prefix = `{"model":"a/alias","input":[{"type":"custom_tool_call","name":"exec","input":"run()","call_id":"x","encrypted_content":"private"}`
	b := f.do(t, f.req(prefix+"]}"), 409)
	if !strings.Contains(b, "缺少对应结果") {
		t.Error(b)
	}
	b = f.do(t, f.req(prefix+`,{"type":"custom_tool_call_output","call_id":"x","output":[{"type":"encrypted_content","encrypted_content":"private"}]}]}`), 409)
	if !strings.Contains(b, "input[1] output[0]") || strings.Contains(b, "private") {
		t.Error(b)
	}
}

func TestProviderErrorPassthrough(t *testing.T) {
	for _, tc := range []struct {
		code       int
		kind, body string
	}{
		{422, "application/json", `{"error":{"code":"invalid_input","message":"tool mismatch","model":"target"}}`},
		{200, "application/json", `{"model":"target","error":{"message":"invalid tool"}}`},
		{200, "text/event-stream", "data: " + `{"type":"response.failed","response":{"model":"target","error":{"code":"overloaded","message":"retry later"}}}` + "\n\n"},
		{200, "text/event-stream", "data: " + `{"type":"error","model":"target","message":"busy"}` + "\n\n"},
	} {
		f := setup(t, func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", tc.kind)
			w.WriteHeader(tc.code)
			fmt.Fprint(w, tc.body)
		})
		if got := f.do(t, f.req(`{"model":"a/alias"}`), tc.code); got != tc.body {
			t.Error(got)
		}
	}
}
