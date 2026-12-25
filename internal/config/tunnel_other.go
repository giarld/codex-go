//go:build !windows && !darwin

package config

import (
	"net"
	"net/netip"
)

func bindTunnel(*net.Dialer, netip.Addr) bool { return false }
