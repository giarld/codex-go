package config

import (
	"context"
	"errors"
	"net"
	"net/netip"
	"net/url"
	"strings"
	"time"
)

var (
	fakeRange      = netip.MustParsePrefix("198.18.0.0/15")
	errNoTunnel    = errors.New("检测到 Fake-IP，未找到可用的代理隧道。请开启代理软件的 TUN 模式，或让该域名返回真实 IP")
	errTunnel      = errors.New("TUN 连接失败，请检查代理软件的分流规则和节点")
	errBlocked     = errors.New("上游地址被拦截，请核对 API 地址及内网、本机授权")
	errUnreachable = errors.New("上游连接失败，请检查服务器和网络")
)

// Only an HTTPS DNS name can use a synthetic address. Literal IPs and
// ordinary interfaces retain the original deny list, even with LAN access.
func (p Provider) fakeCandidate(host string, ip netip.Addr) bool {
	if ip.Zone() != "" || !fakeRange.Contains(ip.Unmap()) {
		return false
	}
	u, err := url.Parse(p.BaseURL)
	if err != nil || u.Scheme != "https" || !strings.EqualFold(host, u.Hostname()) {
		return false
	}
	name := strings.TrimSuffix(host, ".")
	last := strings.LastIndexByte(name, '.')
	return last > 0 && hostname.MatchString(name) && strings.ContainsAny(name[last+1:], "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ")
}

// Resolve once and dial only the checked address. TLS still uses the configured hostname.
func (p Provider) Dial(ctx context.Context, network, address string) (net.Conn, error) {
	host, port, err := net.SplitHostPort(address)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	ips, ok := ctx.Value(addressesKey{}).([]netip.Addr)
	if !ok {
		ips, err = net.DefaultResolver.LookupNetIP(ctx, "ip", host)
		if err != nil {
			return nil, err
		}
	}
	plain := strings.HasPrefix(strings.ToLower(p.BaseURL), "http:")
	result := errBlocked
	for _, ip := range ips {
		ip = ip.Unmap()
		dialer := net.Dialer{KeepAlive: 30 * time.Second}
		if p.fakeCandidate(host, ip) {
			if !bindTunnel(&dialer, ip) {
				result = errNoTunnel
				continue
			}
			result = errTunnel
		} else {
			if !p.Allowed(ip, plain) {
				continue
			}
			result = errUnreachable
		}
		conn, err := dialer.DialContext(ctx, network, net.JoinHostPort(ip.String(), port))
		if err == nil {
			return conn, nil
		}
	}
	return nil, result
}

var blocked = []netip.Prefix{
	netip.MustParsePrefix("0.0.0.0/8"), netip.MustParsePrefix("100.64.0.0/10"),
	netip.MustParsePrefix("192.0.0.0/24"), fakeRange,
	netip.MustParsePrefix("240.0.0.0/4"), netip.MustParsePrefix("2002::/16"),
	netip.MustParsePrefix("2001::/32"), netip.MustParsePrefix("::/96"),
	netip.MustParsePrefix("64:ff9b::/96"), netip.MustParsePrefix("64:ff9b:1::/48"),
}

func (p Provider) Allowed(ip netip.Addr, plain bool) bool {
	ip = ip.Unmap()
	if ip.Zone() != "" || !ip.IsValid() || plain && !p.AllowHTTP {
		return false
	}
	if ip.IsLoopback() {
		return p.AllowLoopback
	}
	if ip.IsPrivate() {
		return p.AllowPrivate
	}
	if plain || !ip.IsGlobalUnicast() {
		return false
	}
	for _, prefix := range blocked {
		if prefix.Contains(ip) {
			return false
		}
	}
	return true
}
