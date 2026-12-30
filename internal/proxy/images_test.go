package proxy

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
)

// Distinct one-pixel fixtures prove the client consumed both tool results.
const mockPixel = "iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAQAAAC1HAwCAAAAC0lEQVR42mNk+A8AAQUBAScY42YAAAAASUVORK5CYII="
const editedPixel = "iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR4nGP4z8DwHwAFAAH/iZk9HQAAAABJRU5ErkJggg=="

func mockImageTool(t *testing.T, w http.ResponseWriter, r *http.Request, body []byte, n int32, linked bool) bool {
	t.Helper()
	var meta struct {
		TurnID string `json:"turn_id"`
	}
	_ = json.Unmarshal([]byte(r.Header.Get("X-Codex-Turn-Metadata")), &meta)
	t.Logf("image step %d %s", n, r.URL.Path)
	if !linked || strings.Contains(r.URL.Path, "/images/") {
		auth, account := "Bearer fake-native-only", "mock-account"
		if linked {
			auth, account = "Bearer isolated-chatgpt/alpha", "workspace-chatgpt/alpha"
		}
		if r.URL.Host != "chatgpt.com" || r.Header.Get("Authorization") != auth || r.Header.Get("ChatGPT-Account-ID") != account || meta.TurnID == "" {
			t.Error("unexpected image destination or authentication")
		}
	}
	if strings.Contains(r.URL.Path, "/images/") {
		var data struct {
			Model, Prompt string
			Images        []json.RawMessage
		}
		if json.Unmarshal(body, &data) != nil || !imageModel.MatchString(data.Model) || data.Prompt != "synthetic-pixel" {
			t.Error("invalid native image payload")
		}
		if meta.TurnID != r.Header.Get("X-Codex-Image-Turn-Id") {
			t.Error("image turn mismatch")
		}
		pixel := mockPixel
		switch {
		case n == 2 && r.URL.Path == "/backend-api/codex/images/generations":
		case n == 4 && r.URL.Path == "/backend-api/codex/images/edits" && len(data.Images) == 1 && bytes.Contains(data.Images[0], []byte(mockPixel)):
			pixel = editedPixel
		default:
			t.Error("unexpected image request")
		}
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("X-Codex-Imagegen-Request-Id", "test-generated")
		fmt.Fprintf(w, `{"created":1,"data":[{"b64_json":"%s"}]}`, pixel)
		return true
	}
	if n == 1 || n == 3 {
		if n == 3 && !bytes.Contains(body, []byte(mockPixel)) {
			t.Error("generation result missing")
		}
		w.Header().Set("Content-Type", "text/event-stream")
		args := map[string]any{"prompt": "synthetic-pixel", "transparent_background": false}
		if n == 3 {
			args["num_last_images_to_include"] = 1
		}
		if linked {
			if n == 1 && !bytes.Contains(body, []byte(`"imagegen"`)) {
				t.Error("missing native image tool")
			}
			mockAgentCall(w, fmt.Sprint(n), "image_gen", "imagegen", args)
			return true
		}
		raw, _ := json.Marshal(args)
		call := "generatedImage(await tools.image_gen__imagegen(" + string(raw) + "))"
		fmt.Fprintf(w, `data: {"type":"response.created","response":{"id":"resp_img_%[1]d","status":"in_progress"}}

data: {"type":"response.output_item.added","output_index":0,"item":{"type":"custom_tool_call","id":"fc_img_%[1]d","call_id":"image_call_%[1]d","namespace":"functions","name":"exec","input":""}}

data: {"type":"response.output_item.done","output_index":0,"item":{"type":"custom_tool_call","id":"fc_img_%[1]d","call_id":"image_call_%[1]d","namespace":"functions","name":"exec","input":%[2]q}}

data: {"type":"response.completed","response":{"id":"resp_img_%[1]d","status":"completed","output":[]}}

`, n, call)
		return true
	}
	if !bytes.Contains(body, []byte(editedPixel)) {
		t.Error("image result not consumed")
	}
	return false
}
