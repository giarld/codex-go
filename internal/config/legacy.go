package config

import (
	"reflect"
	"slices"

	"codex-go/configs"

	"github.com/pelletier/go-toml/v2"
)

var legacyProviders = func() map[string]Provider {
	var old File
	if err := toml.Unmarshal(configs.LegacyProviders, &old); err != nil {
		panic(err)
	}
	return old.Providers
}()

// Preserve edits even when the ID and disabled state still match the example.
func isLegacyExample(id string, p Provider) bool {
	old, ok := legacyProviders[id]
	if !ok || p.Enabled || len(p.Models) != len(old.Models) {
		return false
	}
	// The old admin UI wrote omitted effort lists back as empty arrays.
	p.Models = slices.Clone(p.Models)
	for i, m := range p.Models {
		if len(m.Efforts) == 0 {
			p.Models[i].Efforts = nil
		}
	}
	return reflect.DeepEqual(p, old)
}
