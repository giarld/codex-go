package config

import (
	"context"
	"crypto/tls"
	"errors"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"path"
	"strconv"
	"strings"
	"time"
)

// Only accept a numeric loopback proxy port. Never retain proxy credentials,
// forward to remote proxies, run PAC scripts, or loop back into this gateway.
func parseSystemProxy(value string, port int) *url.URL {
	raw := strings.ToLower(strings.TrimSpace(value))
	if strings.ContainsAny(raw, "=;") {
		parts := strings.Split(raw, ";")
		raw = ""
		for _, part := range parts {
			if addr, ok := strings.CutPrefix(strings.TrimSpace(part), "https="); ok {
				raw = addr
				break
			}
		}
	}
	if raw == "" {
		return nil
	}
	if !strings.Contains(raw, "://") {
		raw = "http://" + raw
	}
	raw = strings.Replace(raw, "://localhost:", "://127.0.0.1:", 1)
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "http" && u.Scheme != "socks5" {
		return nil
	}
	n, err := strconv.Atoi(u.Port())
	if err != nil || n < 1 || n > 65535 || n == port || raw != u.Scheme+"://127.0.0.1:"+strconv.Itoa(n) {
		return nil
	}
	return u
}

func bypassProxy(host, exclusions string) bool {
	host = strings.TrimSuffix(strings.ToLower(host), ".")
	for _, entry := range strings.Split(strings.ToLower(exclusions), ";") {
		pattern := strings.TrimSpace(entry)
		if pattern == "<local>" && !strings.ContainsAny(host, ".:") {
			return true
		}
		if match, _ := path.Match(pattern, host); match {
			return true
		}
	}
	return false
}

var (
	errProxyConnect = errors.New("本机系统代理连接失败，请检查代理软件和监听端口")
	errTLS          = errors.New("上游证书校验失败，请核对 API 域名、系统时间和代理的 HTTPS 设置")
)

// The two pools keep normal/TUN connections separate from explicit system
// proxy tunnels. net/http keys each tunnel by proxy URL and destination IP.
type Transport struct {
	direct, local *http.Transport
	upstream      *url.URL
	provider      Provider
	port          int
	system        func(string, int) *url.URL
	lookup        func(context.Context, string, string) ([]netip.Addr, error)
}

type proxyKey struct{}
type addressesKey struct{}

func (p Provider) NewTransport(port int, probe bool) (*Transport, error) {
	if err := validateURL(p); err != nil {
		return nil, err
	}
	u, _ := url.Parse(p.BaseURL)
	direct := &http.Transport{
		DialContext: p.Dial, DisableKeepAlives: probe, DisableCompression: !probe, MaxIdleConnsPerHost: 8, MaxConnsPerHost: 16,
		IdleConnTimeout: 90 * time.Second, TLSHandshakeTimeout: 10 * time.Second,
		ResponseHeaderTimeout: 10 * time.Minute, MaxResponseHeaderBytes: 64 << 10,
	}
	local := direct.Clone()
	local.Proxy = func(r *http.Request) (*url.URL, error) {
		u, ok := r.Context().Value(proxyKey{}).(*url.URL)
		if !ok || u == nil {
			return nil, errProxyConnect
		}
		return u, nil
	}
	local.DialContext = (&net.Dialer{Timeout: 10 * time.Second, KeepAlive: 30 * time.Second}).DialContext
	local.TLSClientConfig = &tls.Config{ServerName: u.Hostname()}
	return &Transport{direct: direct, local: local, upstream: u, provider: p, port: port, system: SystemProxy, lookup: net.DefaultResolver.LookupNetIP}, nil
}

func (t *Transport) CloseIdleConnections() {
	t.direct.CloseIdleConnections()
	t.local.CloseIdleConnections()
}

func (t *Transport) RoundTrip(req *http.Request) (*http.Response, error) {
	out, tr, err := t.route(req)
	if err != nil {
		if req.Body != nil {
			_ = req.Body.Close()
		}
		return nil, err
	}
	res, err := tr.RoundTrip(out)
	if err != nil && tr == t.local && !errors.Is(err, context.Canceled) {
		var cert *tls.CertificateVerificationError
		if !errors.As(err, &cert) {
			return nil, errProxyConnect
		}
	}
	return res, err
}

// Read the current system setting only for eligible HTTPS requests. No
// polling. Pin the proxy destination to a checked IP so it cannot re-resolve
// the name. Keep the original Host, SNI and certificate verification.
func (t *Transport) route(req *http.Request) (*http.Request, *http.Transport, error) {
	if req.URL.Scheme != t.upstream.Scheme || req.URL.Host != t.upstream.Host {
		return nil, nil, errBlocked
	}
	host := t.upstream.Hostname()
	if ip, err := netip.ParseAddr(host); req.URL.Scheme != "https" || err == nil && !(Provider{}).Allowed(ip, false) {
		return req, t.direct, nil
	}
	proxy := t.system(host, t.port)
	if proxy == nil {
		return req, t.direct, nil
	}
	ctx, cancel := context.WithTimeout(req.Context(), 10*time.Second)
	defer cancel()
	ips, err := t.lookup(ctx, "ip", host)
	if err != nil {
		return nil, nil, err
	}
	var target netip.Addr
	for _, ip := range ips {
		ip = ip.Unmap()
		if t.provider.fakeCandidate(host, ip) || (ip.IsLoopback() || ip.IsPrivate()) && t.provider.Allowed(ip, false) {
			// Reuse this DNS result. The regular dialer checks the actual TUN
			// interface or LAN permission and never sends a local IP to a proxy.
			out := req.WithContext(context.WithValue(req.Context(), addressesKey{}, []netip.Addr{ip}))
			return out, t.direct, nil
		}
		if (Provider{}).Allowed(ip, false) && (!target.IsValid() || !target.Is4() && ip.Is4()) {
			target = ip
		}
	}
	if !target.IsValid() {
		return nil, nil, errBlocked
	}
	port := t.upstream.Port()
	if port == "" {
		port = "443"
	}
	out := req.Clone(context.WithValue(req.Context(), proxyKey{}, proxy))
	out.Host = t.upstream.Host
	out.URL.Host = net.JoinHostPort(target.String(), port)
	return out, t.local, nil
}

// Surface actionable diagnostics, never raw proxy responses, URLs or keys.
func NetworkError(err error) error {
	var network net.Error
	if errors.As(err, &network) && network.Timeout() {
		return errors.New("网络请求超时")
	}
	for _, known := range []error{errNoTunnel, errTunnel, errBlocked, errProxyConnect, errUnreachable} {
		if errors.Is(err, known) {
			return known
		}
	}
	var cert *tls.CertificateVerificationError
	if errors.As(err, &cert) {
		return errTLS
	}
	var dns *net.DNSError
	if errors.As(err, &dns) {
		return errors.New("域名解析失败，请检查 API 地址和 DNS 设置")
	}
	return errors.New("连接失败，请检查网络、上游服务和证书")
}
