package config

import (
	"golang.org/x/sys/windows"
	"net"
	"net/netip"
	"os"
	"testing"
)

func TestProxyTunnel(t *testing.T) {
	for _, tc := range []struct {
		name         string
		kind, status uint32
		want         bool
	}{
		{"FlClash", 53, 1, true}, {"Meta Tunnel", 53, 1, true}, {"sing-box", 131, 1, true},
		{"Wi-Fi", 71, 1, false}, {"FlClash", 6, 1, false}, {"Clash", 53, 2, false}, {"unrelated VPN", 53, 1, false},
	} {
		row := windows.MibIfRow2{Type: tc.kind, OperStatus: tc.status}
		copy(row.Alias[:], windows.StringToUTF16(tc.name))
		if proxyTunnel(&row) != tc.want {
			t.Error(tc)
		}
	}
}

// Optional verification against the current Windows route. No DNS, packets,
// credentials or persistent system changes. Bind an unconnected socket only.
func TestInstalledTunnel(t *testing.T) {
	addr := os.Getenv("CODEX_GO_TEST_TUN_IP")
	if addr == "" {
		t.Skip("no local tunnel selected")
	}
	ip := netip.MustParseAddr(addr)
	d := net.Dialer{}
	if !bindTunnel(&d, ip) || d.Control == nil {
		t.Fatal("no recognized TUN route")
	}
	s, err := windows.Socket(windows.AF_INET, windows.SOCK_STREAM, windows.IPPROTO_TCP)
	if err != nil {
		t.Fatal(err)
	}
	defer windows.Closesocket(s)
	if err = d.Control("tcp4", "", socket(s)); err != nil {
		t.Fatal(err)
	}
	t.Log("verified Windows TUN route and socket interface binding without dialing")
}

type socket windows.Handle

func (s socket) Control(f func(uintptr)) error  { f(uintptr(s)); return nil }
func (s socket) Read(func(uintptr) bool) error  { panic("unexpected socket read") }
func (s socket) Write(func(uintptr) bool) error { panic("unexpected socket write") }
