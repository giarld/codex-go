//go:build !windows && (!darwin || !cgo)

package main

import (
	"context"

	"codex-go/internal/admin"
)

func runTray(context.Context, string, *admin.Language, func() error, func()) {}
