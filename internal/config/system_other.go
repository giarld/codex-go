//go:build !windows && (!darwin || !cgo)

package config

import "net/url"

func SystemProxy(string, int) *url.URL { return nil }
