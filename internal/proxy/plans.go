package proxy

import (
	"bufio"
	"encoding/json"
	jsonv2 "encoding/json/v2"
	"io"
	"mime"
	"net/http"
)

// The linked route always requests SSE, but the upstream media type can be
// absent or inaccurate. Peek only at the first field without consuming it,
// so JSON and errors still go through the normal response handler.
func normalizePlanStream(res *http.Response) {
	if res.StatusCode != http.StatusOK || res.Header.Get("Content-Encoding") != "" {
		return
	}
	if kind, _, _ := mime.ParseMediaType(res.Header.Get("Content-Type")); kind == "text/event-stream" {
		return
	}
	r := bufio.NewReader(res.Body)
	res.Body = struct {
		io.Reader
		io.Closer
	}{r, res.Body}
	first, err := r.Peek(1)
	if err != nil {
		return
	}
	var field string
	switch first[0] {
	case ':':
		field = ":"
	case 'd':
		field = "data:"
	case 'e':
		field = "event:"
	default:
		return
	}
	if prefix, err := r.Peek(len(field)); err == nil && string(prefix) == field {
		res.Header.Set("Content-Type", "text/event-stream")
	}
}

// Keep Codex's image_gen namespace. The hosted Responses tool is a different
// protocol; native generation and editing use the dedicated Images routes.
// Preserve the official schemas and order of the other Codex tools.
func linkedTools(raw []byte) ([]byte, error) {
	// Tool lists recur even with previous_response_id. Inspect their types
	// in one pass and only copy the schemas if an image tool must be removed.
	var specs []struct {
		Type string `json:"type,case:ignore"`
	}
	if jsonv2.Unmarshal(raw, &specs) != nil {
		return nil, errJSON
	}
	var tools []json.RawMessage
	for i, spec := range specs {
		if spec.Type == "image_generation" {
			if tools == nil && json.Unmarshal(raw, &tools) != nil {
				return nil, errJSON
			}
			tools[i] = nil
		}
	}
	if tools == nil {
		return raw, nil
	}
	out := tools[:0]
	for _, tool := range tools {
		if tool != nil {
			out = append(out, tool)
		}
	}
	return json.Marshal(out)
}
