//go:build !darwin

package main

import "net"

func cleanupStaleReopen(addr, marker string)                      {}
func listenReopen(addr, marker string) (*net.UnixListener, error) { return nil, nil }
func serveReopen(ln *net.UnixListener, open func() error)         {}
func requestReopen(addr, marker string) (bool, error)             { return false, nil }
