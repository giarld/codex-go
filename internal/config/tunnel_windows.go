package config

import (
	"math/bits"
	"net"
	"net/netip"
	"strings"
	"syscall"

	"golang.org/x/sys/windows"
)

// Consult the route for this address, not just the list of installed adapters.
func bindTunnel(d *net.Dialer, ip netip.Addr) bool {
	if !fakeRange.Contains(ip) {
		return false
	}
	var row windows.MibIfRow2
	dest := &windows.SockaddrInet4{Addr: ip.As4()}
	if windows.GetBestInterfaceEx(dest, &row.InterfaceIndex) != nil ||
		row.InterfaceIndex == 0 ||
		windows.GetIfEntry2Ex(windows.MibIfEntryNormalWithoutStatistics, &row) != nil ||
		!proxyTunnel(&row) {
		return false
	}
	// A TUN adapter can itself be numbered from the synthetic range. Its
	// local address must never act as an implicit loopback permission.
	addresses, err := net.InterfaceAddrs()
	if err != nil {
		return false
	}
	for _, address := range addresses {
		if local, ok := address.(*net.IPNet); ok && local.IP.Equal(ip.AsSlice()) {
			return false
		}
	}

	// Pin this socket to the checked IPv4 interface. IP_UNICAST_IF takes its
	// index in network byte order, even on little-endian Windows.
	const ipUnicastIF = 31
	idx := bits.ReverseBytes32(row.InterfaceIndex)
	d.Control = func(_, _ string, c syscall.RawConn) error {
		var setErr error
		if err := c.Control(func(fd uintptr) {
			setErr = windows.SetsockoptInt(windows.Handle(fd), windows.IPPROTO_IP, ipUnicastIF, int(idx))
		}); err != nil {
			return err
		}
		return setErr
	}
	return true
}

func proxyTunnel(row *windows.MibIfRow2) bool {
	const ifTypePropVirtual = 53
	if row.OperStatus != windows.IfOperStatusUp || row.Type != ifTypePropVirtual && row.Type != windows.IF_TYPE_TUNNEL {
		return false
	}
	name := strings.ToLower(windows.UTF16ToString(row.Alias[:]) + " " + windows.UTF16ToString(row.Description[:]))
	for _, marker := range []string{"clash", "meta tunnel", "mihomo", "sing-box", "singbox", "v2ray", "xray", "wintun"} {
		if strings.Contains(name, marker) {
			return true
		}
	}
	return false
}
