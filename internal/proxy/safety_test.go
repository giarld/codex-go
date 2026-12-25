package proxy

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
)

func TestStatsAndMessageIDs(t *testing.T) {
	f := setup(t, func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		if !json.Valid(b) || strings.Contains(string(b), "private-id") || strings.Count(string(b), `"call_id":"pair"`) != 2 {
			t.Errorf("bad transcript %s", b)
		}
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, "data: {\"type\":\"response.completed\",\"response\":{\"usage\":{\"input_tokens\":13,\"output_tokens\":7}}}\n\n")
	})
	body := `{"model":"a/alias","input":[{"id":"private-id","type":"message","role":"assistant","content":"hello"},{"type":"function_call","id":"private-id2","call_id":"pair","name":"test","arguments":"{}"},{"type":"function_call_output","id":"private-id3","call_id":"pair","output":"ok"}]}`
	f.do(t, f.req(body), 200)
	r := f.req("")
	r.URL.Path = "/_control/stats"
	f.do(t, r, 403)
	r.Header.Set("Authorization", "Bearer "+admin)
	b := f.do(t, r, 200)
	var stats struct{ Providers map[string]Counts }
	if json.Unmarshal([]byte(b), &stats) != nil || strings.Contains(b, "hello") || strings.Contains(b, "secret") {
		t.Fatal("bad stats")
	}
	a := stats.Providers["a"]
	if a.Errors != 0 || a.Input != 13 || a.Output != 7 || a.Requests != 1 || a.Inflight != 0 || stats.Providers["b"].Requests != 0 {
		t.Fatal(b)
	}
}

func TestOversizedEvent(t *testing.T) {
	f := setup(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, "data: "+strings.Repeat("x", maxEvent)+"\n\n")
	})
	res, err := f.client.Do(f.req(`{"model":"a/alias"}`))
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	if _, err := io.Copy(io.Discard, res.Body); err == nil {
		t.Fatal("oversized event silently accepted")
	}
}
