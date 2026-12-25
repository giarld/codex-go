package config

import (
	"net"
	"net/netip"
	"os"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"time"
	"unsafe"

	"golang.org/x/sys/unix"
)

var routeSeq atomic.Int32

// RTM_GET asks the kernel which route would win without sending a packet
// to the synthetic address. Ignore unrelated routing notifications.
func routeIndex(ip netip.Addr) int {
	syscall.ForkLock.RLock()
	fd, err := unix.Socket(unix.AF_ROUTE, unix.SOCK_RAW, unix.AF_INET)
	if err == nil {
		unix.CloseOnExec(fd)
	}
	syscall.ForkLock.RUnlock()
	if err != nil {
		return 0
	}
	defer unix.Close(fd)
	timeout := unix.NsecToTimeval((250 * time.Millisecond).Nanoseconds())
	if unix.SetsockoptTimeval(fd, unix.SOL_SOCKET, unix.SO_RCVTIMEO, &timeout) != nil {
		return 0
	}
	var request struct {
		header unix.RtMsghdr
		dest   unix.RawSockaddrInet4
	}
	request.header = unix.RtMsghdr{
		Msglen: uint16(unsafe.Sizeof(request)), Version: unix.RTM_VERSION, Type: unix.RTM_GET,
		Addrs: unix.RTA_DST, Pid: int32(os.Getpid()), Seq: routeSeq.Add(1),
	}
	request.dest = unix.RawSockaddrInet4{Len: unix.SizeofSockaddrInet4, Family: unix.AF_INET, Addr: ip.As4()}
	msg := unsafe.Slice((*byte)(unsafe.Pointer(&request)), unsafe.Sizeof(request))
	if n, err := unix.Write(fd, msg); err != nil || n != len(msg) {
		return 0
	}
	var buf [2048]byte
	for range 16 {
		n, err := unix.Read(fd, buf[:])
		if err != nil || n < unix.SizeofRtMsghdr {
			return 0
		}
		h := (*unix.RtMsghdr)(unsafe.Pointer(&buf[0]))
		if h.Version != unix.RTM_VERSION || h.Type != unix.RTM_GET || h.Pid != request.header.Pid || h.Seq != request.header.Seq {
			continue
		}
		if h.Errno != 0 || int(h.Msglen) != n || h.Flags&unix.RTF_UP == 0 ||
			h.Flags&(unix.RTF_REJECT|unix.RTF_BLACKHOLE|unix.RTF_LOCAL) != 0 {
			return 0
		}
		return int(h.Index)
	}
	return 0
}

// An arbitrary VPN is also named utunN. Require the selected point-to-point
// interface to have an IPv4 address in the synthetic range itself.
func proxyTunnel(iface *net.Interface, addresses []net.Addr) bool {
	suffix, ok := strings.CutPrefix(iface.Name, "utun")
	_, err := strconv.ParseUint(suffix, 10, 32)
	const required = net.FlagUp | net.FlagRunning | net.FlagPointToPoint
	if !ok || err != nil || iface.Flags&required != required || iface.Flags&net.FlagLoopback != 0 {
		return false
	}
	for _, addr := range addresses {
		if local, ok := addr.(*net.IPNet); ok {
			ip, _ := netip.AddrFromSlice(local.IP)
			if fakeRange.Contains(ip.Unmap()) {
				return true
			}
		}
	}
	return false
}

func bindTunnel(d *net.Dialer, ip netip.Addr) bool {
	if !fakeRange.Contains(ip) {
		return false
	}
	iface, err := net.InterfaceByIndex(routeIndex(ip))
	if err != nil {
		return false
	}
	addresses, err := iface.Addrs()
	if err != nil || !proxyTunnel(iface, addresses) {
		return false
	}
	all, err := net.InterfaceAddrs()
	if err != nil {
		return false
	}
	for _, address := range all {
		if local, ok := address.(*net.IPNet); ok && local.IP.Equal(ip.AsSlice()) {
			return false
		}
	}
	d.Control = bindIPv4(iface.Index)
	return true
}

func bindIPv4(index int) func(string, string, syscall.RawConn) error {
	return func(_, _ string, c syscall.RawConn) error {
		var setErr error
		if err := c.Control(func(fd uintptr) {
			setErr = unix.SetsockoptInt(int(fd), unix.IPPROTO_IP, unix.IP_BOUND_IF, index)
		}); err != nil {
			return err
		}
		return setErr
	}
}
