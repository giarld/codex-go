package proxy

import (
	"bytes"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"codex-go/internal/integration"
	"github.com/klauspost/compress/zstd"
)

func TestNativeIsolation(t *testing.T) {
	const prefix = "/native/mock/v1"
	var n *Native
	f := setup(t, func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		if bytes.Contains(raw, []byte(`"input"`)) {
			const want = `{"model":"target","input":[{"type":"message","role":"user","content":"review"},{"type":"function_call","call_id":"pair","name":"run","arguments":"{}"},{"type":"function_call_output","call_id":"pair","output":"result"}]}`
			const withGap = `{"model":"target","input":[{"type":"message","role":"user","content":"review"},` + missingContextNotice + `]}`
			if string(raw) != want && string(raw) != withGap {
				t.Errorf("unexpected replay: %s", raw)
			}
		}
		if r.Header.Get("Authorization") != "Bearer secret-b" || r.Header.Get("ChatGPT-Account-ID") != "" || r.Header.Get("Cookie") != "" || r.Header.Get("X-OpenAI-Subagent") != "" || bytes.Contains(raw, []byte("private")) {
			t.Error("credential leak")
		}
		fmt.Fprint(w, `{"model":"target"}`)
	}, func(g *Gateway) http.Handler { n = NewNative(g); return n })
	n.Set(integration.Plan{Active: true, Prefix: prefix, Official: []integration.Mode{{Slug: "native"}}})
	enc, err := zstd.NewWriter(nil, zstd.WithEncoderConcurrency(1))
	if err != nil {
		t.Fatal(err)
	}
	defer enc.Close()
	calls := 0
	var expected []byte
	n.official.Transport = roundTrip(func(r *http.Request) (*http.Response, error) {
		calls++
		body, _ := io.ReadAll(r.Body)
		if r.URL.String() != "https://chatgpt.com/backend-api/codex/responses" || r.Header.Get("Authorization") != "Bearer synthetic-native" || r.Header.Get("ChatGPT-Account-ID") != "test-user" || r.Header.Get("X-OpenAI-Subagent") != "test" || r.Header.Get("Cookie") != "" || !bytes.Equal(body, expected) {
			t.Error("native route not transparent")
		}
		rec := httptest.NewRecorder()
		rec.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(rec, "data: {\"type\":\"response.completed\"}\n\n")
		return rec.Result(), nil
	})
	send := func(payload string, code int) string {
		expected = enc.EncodeAll([]byte(payload), nil)
		r := f.req(string(expected))
		r.URL.Path = prefix + "/responses"
		r.Header.Set("Authorization", "Bearer synthetic-native")
		r.Header.Set("Cookie", "account=private")
		r.Header.Set("Content-Encoding", "zstd")
		r.Header.Set("ChatGPT-Account-ID", "test-user")
		r.Header.Set("X-OpenAI-Subagent", "test")
		return f.do(t, r, code)
	}
	for _, tier := range []string{"priority", "ultrafast"} {
		for _, effort := range []string{"ultra", "persistent"} {
			b := send(fmt.Sprintf(`{"model":"native","service_tier":"%s","reasoning":{"effort":"%s"},"input":[{"type":"computer_call_output","call_id":"sample"}],"tools":[{"type":"computer_use_preview"},{"type":"function","name":"spawn_agent"}]}`, tier, effort), 200)
			if !strings.Contains(b, "response.completed") {
				t.Fatal(b)
			}
		}
	}
	if b := send(`{"model":"b/alias","client_metadata":{"id":"private"}}`, 200); !strings.Contains(b, "b/alias") {
		t.Error(b)
	}
	send(`{"model":"native","model":"b/alias"}`, 400)
	send(`{"model":"b/alias","previous_response_id":"private"}`, 409)
	const history = `{"model":"b/alias","input":[{"type":"message","role":"user","content":"review"},{"type":"reasoning","id":"private","summary":[{"text":"private"}],"encrypted_content":"private"}`
	const searches = `,{"type":"web_search_call","id":"private","encrypted_content":"private","status":"completed","action":{"type":"search","query":"private"}},{"type":"web_search_call","id":"private","action":{"type":"open_page","url":"private"}}`
	const pair = `,{"type":"function_call","call_id":"pair","name":"run","arguments":"{}"},{"type":"function_call_output","call_id":"pair","output":"result"}]}`
	send(history+pair, 200)
	send(history+searches+pair, 200)
	send(strings.Replace(history, "b/alias", "native", 1)+searches+pair, 200)
	send(history+searches+`,{"type":"compaction","encrypted_content":"private"}]}`, 200)
	send(strings.Replace(history, "b/alias", "native", 1)+`,{"type":"compaction","encrypted_content":"private"}]}`, 200)
	send(history+`,{"type":"function_call_output","call_id":"pair","output":"result"}]}`, 409)
	send(history+`,{"type":"message","encrypted_content":"private"}]}`, 409)
	send(history+`,{"type":"compaction"}]}`, 409)
	send(`{"model":"not-in-catalog"}`, 400)
	if calls != 6 {
		t.Fatal("unintended official requests")
	}
	n.Set(integration.Plan{})
	send(`{"model":"native"}`, 403)
}

func TestNativeLargeZstdReplay(t *testing.T) {
	const prefix = "/native/mock/v1"
	var n *Native
	f := setup(t, func(http.ResponseWriter, *http.Request) {
		t.Error("unexpected third party request")
	}, func(g *Gateway) http.Handler { n = NewNative(g); return n })
	defer n.Close()
	n.Set(integration.Plan{Active: true, Prefix: prefix, Official: []integration.Mode{{Slug: "native"}}})
	enc, err := zstd.NewWriter(nil, zstd.WithEncoderConcurrency(1))
	if err != nil {
		t.Fatal(err)
	}
	defer enc.Close()

	// Each frame is small, but together they hold one valid request >64 MiB.
	image := `{"type":"input_image","image_url":"data:image/png;base64,` + strings.Repeat("A", 256<<10) + `"}`
	raw := enc.EncodeAll([]byte(`{"input":[{"type":"custom_tool_call_output","output":[`+image), nil)
	raw = append(raw, bytes.Repeat(enc.EncodeAll([]byte(","+image), nil), 256)...)
	raw = enc.EncodeAll([]byte(`]},{"role":"user","content":"continue"}],"model":"native"}`), raw)
	calls := 0
	n.official.Transport = roundTrip(func(r *http.Request) (*http.Response, error) {
		calls++
		b, err := io.ReadAll(r.Body)
		if err != nil || r.Header.Get("Content-Encoding") != "zstd" || !bytes.Equal(b, raw) {
			t.Error("official compressed bytes changed")
		}
		return httptest.NewRecorder().Result(), nil
	})
	send := func(data []byte, code int) string {
		r := f.req(string(data))
		r.URL.Path = prefix + "/responses"
		r.Header.Set("Content-Encoding", "zstd")
		return f.do(t, r, code)
	}
	send(raw, 200)
	// A second document is still invalid, even after a large valid frame.
	send(append(bytes.Clone(raw), enc.EncodeAll([]byte("{}"), nil)...), 400)
	bad := enc.EncodeAll([]byte(`{"model":"native"}`), nil)
	for _, data := range [][]byte{bad[:len(bad)-1], []byte("not a frame"), nil} {
		if msg := send(data, 400); !strings.Contains(msg, "Zstd") || strings.Contains(msg, "64 MiB") {
			t.Error(msg)
		}
	}
	if calls != 1 {
		t.Fatal("expected one official request")
	}
}

func TestNativeModelValidation(t *testing.T) {
	for _, payload := range []string{
		`{"model":"native","input":[{"k":1,"\u006b":2}]}`,
		`{"model":"native","Model":"native"}`,
		`{"model":"native","m\u006fdel":"native"}`,
		`{"model":"native"} {}`,
		`{"input":[{"model":"native"}]}`,
		`{"model":"native","input":[}`,
	} {
		if _, err := nativeModel(strings.NewReader(payload), false); err == nil {
			t.Errorf("accepted ambiguous request %s", payload)
		}
	}
}
