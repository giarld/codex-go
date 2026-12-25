package config

import (
	"net"
	"net/netip"
	"syscall"
	"testing"

	"golang.org/x/sys/unix"
)

func TestProxyTunnel(t *testing.T) {
	const up = net.FlagUp | net.FlagRunning | net.FlagPointToPoint
	for _, tc := range []struct {
		name, ip string
		flags    net.Flags
		want     bool
	}{
		{"utun3", "198.18.0.1", up, true},
		{"utun12", "198.19.0.1", up, true},
		{"utun", "198.18.0.1", up, false},
		{"utun2", "10.0.0.1", up, false},
		{"en0", "198.18.0.1", up, false},
		{"utun4", "198.18.0.1", up &^ net.FlagUp, false},
		{"utun4", "198.18.0.1", up &^ net.FlagPointToPoint, false},
		{"utun5", "198.18.0.1", up | net.FlagLoopback, false},
	} {
		iface := &net.Interface{Name: tc.name, Flags: tc.flags}
		if proxyTunnel(iface, []net.Addr{&net.IPNet{IP: net.ParseIP(tc.ip)}}) != tc.want {
			t.Error(tc)
		}
	}
}

func TestLoopbackRoute(t *testing.T) {
	// A second loopback IP exercises RTM_GET without a real upstream or VPN.
	index := routeIndex(netip.MustParseAddr("127.0.0.2"))
	iface, err := net.InterfaceByIndex(index)
	if err != nil || iface.Flags&net.FlagLoopback == 0 {
		t.Fatalf("loopback route index=%d, err=%v", index, err)
	}
	// Verify IP_BOUND_IF on a fresh loopback-only socket without dialing.
	var bound int
	lc := net.ListenConfig{Control: func(network, address string, c syscall.RawConn) error {
		if err := bindIPv4(index)(network, address, c); err != nil {
			return err
		}
		var getErr error
		if err := c.Control(func(fd uintptr) {
			bound, getErr = unix.GetsockoptInt(int(fd), unix.IPPROTO_IP, unix.IP_BOUND_IF)
		}); err != nil {
			return err
		}
		return getErr
	}}
	ln, err := lc.Listen(t.Context(), "tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	if bound != index {
		t.Fatalf("IP_BOUND_IF=%d, want %d", bound, index)
	}
}
