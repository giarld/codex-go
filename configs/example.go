// Package configs embeds the safe starter configuration.
package configs

import _ "embed"

//go:embed config.example.toml
var Example []byte

// LegacyProviders is the frozen set of disabled examples shipped before 0.4.2.
// Never append it to a new configuration.
//
//go:embed legacy-providers.toml
var LegacyProviders []byte
