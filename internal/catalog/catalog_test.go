package catalog

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"codex-go/internal/config"
)

func TestInputModalities(t *testing.T) {
	for _, tc := range []struct {
		model config.Model
		want  []string
	}{
		{config.Model{ID: "gpt-6.3-astra"}, []string{"text"}},
		{config.Model{Image: true}, []string{"text", "image"}},
		{config.Model{Audio: true}, []string{"text", "audio"}},
		{config.Model{Image: true, Audio: true}, []string{"text", "image", "audio"}},
	} {
		b, err := Render(&config.Config{Routes: map[string]config.Route{
			"p/test": {Slug: "p/test", Model: tc.model},
		}})
		if err != nil {
			t.Fatal(err)
		}
		var result struct {
			Models []struct {
				Inputs []string `json:"input_modalities"`
			}
		}
		if err := json.Unmarshal(b, &result); err != nil {
			t.Fatal(err)
		}
		if len(result.Models) != 1 || !slices.Equal(result.Models[0].Inputs, tc.want) {
			t.Errorf("model %+v: got %v, want %v", tc.model, result.Models, tc.want)
		}
	}
}

func TestPublish(t *testing.T) {
	path := filepath.Join(t.TempDir(), "catalog.json")
	c := &config.Config{Routes: map[string]config.Route{
		"p/b": {Slug: "p/b", Model: config.Model{Priority: 10}},
		"p/a": {Slug: "p/a", Model: config.Model{Image: true, Window: 64000, Default: "low", Efforts: []string{"low"}}},
	}}
	changed, err := Refresh(path, c)
	if !changed || err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(path)
	var parsed struct{ Models []map[string]any }
	if json.Unmarshal(b, &parsed) != nil || len(parsed.Models) != 2 || parsed.Models[0]["slug"] != "p/a" || parsed.Models[0]["context_window"] != 64000.0 {
		t.Fatal(string(b))
	}
	if model := parsed.Models[1]; model["context_window"] != float64(DefaultWindow) || model["max_context_window"] != float64(DefaultWindow) {
		t.Fatal("standalone model without a configured limit needs a context window")
	}
	changed, err = Refresh(path, c)
	if changed || err != nil {
		t.Fatal(err)
	}
	delete(c.Routes, "p/b")
	changed, err = Refresh(path, c)
	if !changed || err != nil {
		t.Fatal(err)
	}
	prev, _ := os.ReadFile(path)
	c.Routes = nil
	if _, err = Refresh(path, c); err == nil {
		t.Fatal("empty catalog accepted")
	}
	after, _ := os.ReadFile(path)
	if string(after) != string(prev) {
		t.Fatal("last known catalog lost")
	}
}
