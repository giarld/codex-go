// Package catalog renders explicitly configured model aliases for Codex.
package catalog

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"

	"codex-go/internal/config"
)

// Preset is deliberately narrow. Matching a model ID does not transfer
// provider-specific tools, server state, instructions or subscription features.
type Preset struct {
	Efforts []string `json:"efforts"`
	Default string   `json:"default"`
	Window  int64    `json:"context_window,omitempty"`
}

// A local budget, not a claim about an unknown provider's capacity.
const DefaultWindow = 128000

func Render(c *config.Config) ([]byte, error) {
	return RenderWithPresets(c, nil)
}

func RenderWithPresets(c *config.Config, presets map[string]Preset) ([]byte, error) {
	models := make([]map[string]any, 0, len(c.Routes))
	for _, r := range c.Sorted() {
		m := r.Model
		// Work on the value copy only. Blank TOML fields keep tracking the
		// next cache refresh. Aliases are local UI names, never lookup keys.
		preset := presets[m.ID]
		description := c.Providers[r.ProviderID].Name + " · " + m.ID
		summary := "none"
		searchTool := false
		linked := strings.HasPrefix(r.ProviderID, config.PlanPrefix)
		if linked {
			searchTool = m.SearchTool
			if m.Summary {
				summary = "auto"
			}
			// Never infer a second account's capabilities from the primary.
			preset = Preset{}
			description = "关联订阅 · " + m.DisplayName
		}
		if len(m.Efforts) == 0 && m.Default == "" {
			m.Efforts, m.Default = preset.Efforts, preset.Default
		}
		if m.Window <= 0 {
			m.Window = preset.Window
		}
		if m.Window <= 0 {
			m.Window = DefaultWindow
		}
		modalities := []string{"text"}
		if m.Image {
			modalities = append(modalities, "image")
		}
		if m.Audio {
			modalities = append(modalities, "audio")
		}
		levels := make([]map[string]string, 0, len(m.Efforts))
		for _, effort := range m.Efforts {
			levels = append(levels, map[string]string{"effort": effort, "description": effort})
		}
		row := map[string]any{
			"slug": r.Slug, "display_name": m.DisplayName, "description": description,
			"supported_reasoning_levels": levels, "shell_type": "unified_exec", "visibility": "list",
			"supported_in_api": true, "priority": m.Priority, "upgrade": nil, "availability_nux": nil,
			"base_instructions":                    "You are a coding assistant. Follow the user's instructions and applicable permissions. Verify changes and report limitations.",
			"supports_reasoning_summary_parameter": m.Summary, "default_reasoning_summary": summary,
			"support_verbosity": false, "input_modalities": modalities,
			"truncation_policy":            map[string]any{"mode": "tokens", "limit": 10000},
			"experimental_supported_tools": []string{}, "supports_search_tool": searchTool, "use_responses_lite": false,
		}
		if c.HiddenModels[r.Slug] {
			row["visibility"] = "hide"
		}
		if m.Default != "" {
			row["default_reasoning_level"] = m.Default
		}
		// Third-party budgets stay fixed. A linked model can advertise a
		// larger optional window without changing its default context.
		row["context_window"] = m.Window
		row["max_context_window"] = m.Window
		if linked {
			// Advertise the option only. The client chooses the tier for each turn.
			if m.Fast {
				row["service_tiers"] = []map[string]string{{
					"id": "priority", "name": "Fast", "description": "Faster responses with higher usage.",
				}}
			}
			if m.MaxWindow > m.Window {
				row["max_context_window"] = m.MaxWindow
			}
			if m.EffectiveWindowPercent > 0 {
				row["effective_context_window_percent"] = m.EffectiveWindowPercent
			}
			if m.ExperimentalContext {
				row["supports_experimental_context"] = true
			}
			if m.AutoCompactTokenLimit > 0 {
				row["auto_compact_token_limit"] = m.AutoCompactTokenLimit
			}
		}
		models = append(models, row)
	}
	return json.MarshalIndent(map[string]any{"models": models}, "", "  ")
}

// Refresh publishes only complete snapshots. An empty catalog breaks client startup.
func Refresh(path string, c *config.Config) (bool, error) {
	if len(c.Routes) == 0 {
		return false, errors.New("没有启用的模型，未改动已有目录")
	}
	b, err := Render(c)
	if err != nil {
		return false, err
	}
	prev, err := os.ReadFile(path)
	if err == nil && bytes.Equal(prev, b) {
		return false, nil
	}
	if err != nil && !os.IsNotExist(err) {
		return false, err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".catalog-*")
	if err != nil {
		return false, err
	}
	defer os.Remove(tmp.Name())
	_, err = tmp.Write(b)
	if err == nil {
		err = tmp.Sync()
	}
	closeErr := tmp.Close()
	if err != nil {
		return false, err
	}
	if closeErr != nil {
		return false, closeErr
	}
	if err = os.Rename(tmp.Name(), path); err != nil {
		return false, err
	}
	return true, nil
}
