//go:build !windows && (!darwin || !cgo)

package main

import "context"

func runTray(context.Context, string, func() error, func()) {}
