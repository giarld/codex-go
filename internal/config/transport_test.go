package config

import (
	"bufio"
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"strings"
	"testing"
	"time"
)

func TestFakeIPPolicy(t *testing.T) {
	p := Provider{BaseURL: "https://api.example.com/v1", AllowPrivate: true, AllowLoopback: true, AllowHTTP: true}
	for _, a := range []string{"198.18.0.111", "198.19.255.254", "::ffff:198.18.0.5"} {
		ip := netip.MustParseAddr(a)
		if p.Allowed(ip, false) || !p.fakeCandidate("api.example.com", ip) || p.fakeCandidate("other.example.com", ip) {
			t.Error(a)
		}
		ipURL := Provider{BaseURL: "https://" + net.JoinHostPort(a, "443")}
		if validateURL(ipURL) == nil || ipURL.fakeCandidate(a, ip) {
			t.Error("literal accepted")
		}
	}
	for _, a := range []string{"10.0.0.1", "127.0.0.1", "169.254.169.254", "198.20.0.1", "::1", "100.64.0.1"} {
		if p.fakeCandidate("api.example.com", netip.MustParseAddr(a)) {
			t.Error(a)
		}
	}
	p.BaseURL = "http://api.example.com/v1"
	if p.fakeCandidate("api.example.com", netip.MustParseAddr("198.18.0.111")) {
		t.Fatal("plaintext fake IP")
	}
}

func TestLocalProxyPolicy(t *testing.T) {
	for _, v := range []string{"https://127.0.0.1:8888", "http://proxy:80", "http://192.168.0.1:80", "http://127.0.0.1:10101", "http://127.0.0.1:0", "http://127.0.0.1:65536", "http://user:key@127.0.0.1:9876", "http://127.0.0.1:8765/", "socks5://127.0.0.1:7890?key=secret", "file:///test"} {
		if parseSystemProxy(v, 10101) != nil {
			t.Errorf("unexpected proxy %q", v)
		}
	}
	for input, want := range map[string]string{
		"127.0.0.1:7890": "http://127.0.0.1:7890",
		"http=127.0.0.1:8888;https=localhost:8889": "http://127.0.0.1:8889",
		"socks5://localhost:1080":                  "socks5://127.0.0.1:1080",
		"http=localhost:7890":                      "", "http://user@localhost:89": "", "example.net:88": "", "127.0.0.1:10101": "",
	} {
		var got string
		if val := parseSystemProxy(input, 10101); val != nil {
			got = val.String()
		}
		if got != want {
			t.Error(input, got)
		}
	}

	if !bypassProxy("api.example.net", "<local>;*.example.net;localhost") || bypassProxy("api.example.net", "<local>;*.other.net") || !bypassProxy("echo", "<local>") {
		t.Fatal("proxy bypass list")
	}
}

func TestProxyPin(t *testing.T) {
	p := Provider{BaseURL: "https://api.example.com:8443/v1"}
	tr, err := p.NewTransport(10101, false)
	if err != nil {
		t.Fatal(err)
	}
	req, _ := http.NewRequest("GET", p.BaseURL+"/models", nil)
	var current *url.URL
	tr.system = func(string, int) *url.URL { return current }
	tr.lookup = func(context.Context, string, string) ([]netip.Addr, error) {
		t.Fatal("unexpected DNS")
		return nil, nil
	}
	if got, pool, err := tr.route(req); err != nil || got != req || pool != tr.direct {
		t.Fatal("default path changed")
	}
	current = parseSystemProxy("127.0.0.1:7890", 10101)
	for _, a := range []string{"::ffff:127.0.0.1", "198.18.0.111", "fe80::1", "10.0.0.5", "169.254.169.254", "2001:db8::1", "192.0.2.11"} {
		tr.lookup = func(context.Context, string, string) ([]netip.Addr, error) {
			return []netip.Addr{netip.MustParseAddr(a)}, nil
		}
		got, pool, err := tr.route(req)
		switch a {
		case "192.0.2.11", "2001:db8::1":
			if err != nil || pool != tr.local || got.URL.Host != net.JoinHostPort(a, "8443") || got.Host != "api.example.com:8443" || req.URL.Host != got.Host {
				t.Fatal("pin", a, err)
			}
		case "198.18.0.111":
			if err != nil || pool != tr.direct || got.Context().Value(addressesKey{}).([]netip.Addr)[0].String() != a {
				t.Error(a, err)
			}
		default:
			if !errors.Is(err, errBlocked) {
				t.Error(a, err)
			}
		}
	}
	current = nil
	if got, pool, err := tr.route(req); err != nil || got != req || pool != tr.direct {
		t.Fatal("system change ignored")
	}
}

// The local test proxy terminates only the mock TLS service. No external
// sockets, environment proxy, OS certificate changes, or real credentials.
func TestLocalProxyTLS(t *testing.T) {
	cert := httptest.NewTLSServer(http.NotFoundHandler())
	defer cert.Close()
	for _, scheme := range []string{"http", "socks5"} {
		for _, endpoint := range []string{"/models", "/responses", "/responses/compact"} {
			t.Run(scheme+endpoint, func(t *testing.T) {
				ln, err := net.Listen("tcp4", "127.0.0.1:0")
				if err != nil {
					t.Fatal(err)
				}
				defer ln.Close()
				p := Provider{BaseURL: "https://api.example.com/v1"}
				probe := endpoint == "/models"
				tr, err := p.NewTransport(10101, probe)
				if err != nil {
					t.Fatal(err)
				}
				defer tr.CloseIdleConnections()
				tr.system = func(string, int) *url.URL { return parseSystemProxy(scheme+"://"+ln.Addr().String(), 10101) }
				tr.local.TLSClientConfig.RootCAs = x509.NewCertPool()
				tr.local.TLSClientConfig.RootCAs.AddCert(cert.Certificate())
				tr.lookup = func(context.Context, string, string) ([]netip.Addr, error) {
					return []netip.Addr{netip.MustParseAddr("127.0.0.1"), netip.MustParseAddr("192.0.2.11")}, nil
				}
				finished := make(chan error, 1)
				go func() { finished <- mockTunnel(ln, scheme, cert.TLS, endpoint) }()
				ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
				defer cancel()
				req, _ := http.NewRequestWithContext(ctx, "POST", p.BaseURL+endpoint, strings.NewReader("mock-input"))
				if probe {
					req, _ = http.NewRequestWithContext(ctx, "GET", p.BaseURL+endpoint, nil)
				}
				req.Header.Set("Authorization", "Bearer mock-provider")
				res, err := tr.RoundTrip(req)
				if err != nil {
					t.Fatal(err)
				}
				defer res.Body.Close()
				b, err := io.ReadAll(res.Body)
				want := "data: ok\n\n"
				if probe {
					want = `{"data":[{"id":"mock"}]}`
				}
				if err != nil || string(b) != want {
					t.Fatal("unexpected response", err)
				}
				if err := <-finished; err != nil {
					t.Fatal(err)
				}
			})
		}
	}

}

func mockTunnel(ln net.Listener, scheme string, cfg *tls.Config, endpoint string) error {
	c, err := ln.Accept()
	if err != nil {
		return err
	}
	defer c.Close()
	c.SetDeadline(time.Now().Add(5 * time.Second))
	if scheme == "http" {
		r, err := http.ReadRequest(bufio.NewReader(c))
		if err != nil {
			return err
		}
		if r.Method != "CONNECT" || r.Host != "192.0.2.11:443" || r.Header.Get("Authorization") != "" || r.Header.Get("Proxy-Authorization") != "" {
			return errors.New("invalid CONNECT")
		}
		fmt.Fprint(c, "HTTP/1.1 200 Connection Established\r\n\r\n")
	} else {
		var b [10]byte
		if _, err := io.ReadFull(c, b[:3]); err != nil || !bytes.Equal(b[:3], []byte{5, 1, 0}) {
			return errors.New("invalid SOCKS greeting")
		}
		c.Write([]byte{5, 0})
		if _, err := io.ReadFull(c, b[:]); err != nil || !bytes.Equal(b[:], []byte{5, 1, 0, 1, 192, 0, 2, 11, 1, 187}) {
			return errors.New("invalid SOCKS target")
		}
		c.Write([]byte{5, 0, 0, 1, 127, 0, 0, 1, 0, 1})
	}
	tlsConn := tls.Server(c, cfg)
	r, err := http.ReadRequest(bufio.NewReader(tlsConn))
	if err != nil {
		return err
	}
	defer r.Body.Close()
	b, err := io.ReadAll(r.Body)
	if err != nil || tlsConn.ConnectionState().ServerName != "api.example.com" || r.Host != "api.example.com" || r.URL.Path != "/v1"+endpoint || r.Header.Get("Authorization") != "Bearer mock-provider" {
		return errors.New("wrong HTTPS destination or body")
	}
	if endpoint == "/models" {
		if r.Method != "GET" || len(b) != 0 {
			return errors.New("unexpected probe")
		}
		payload := `{"data":[{"id":"mock"}]}`
		_, err = fmt.Fprintf(tlsConn, "HTTP/1.1 200 OK\r\nContent-Type: application/json\r\nConnection: close\r\nContent-Length: %d\r\n\r\n%s", len(payload), payload)
		return err
	}
	if r.Method != "POST" || string(b) != "mock-input" {
		return errors.New("wrong body")
	}
	_, err = fmt.Fprint(tlsConn, "HTTP/1.1 200 OK\r\nContent-Type: text/event-stream\r\nConnection: close\r\nContent-Length: 10\r\n\r\ndata: ok\n\n")
	return err
}

func TestNoProxyFallback(t *testing.T) {
	p := Provider{BaseURL: "https://api.example.com/v1"}
	tr, err := p.NewTransport(10101, true)
	if err != nil {
		t.Fatal(err)
	}
	defer tr.CloseIdleConnections()
	tr.system = func(string, int) *url.URL { return parseSystemProxy("127.0.0.1:8888", 10101) }
	tr.lookup = func(context.Context, string, string) ([]netip.Addr, error) {
		return []netip.Addr{netip.MustParseAddr("192.0.2.11")}, nil
	}
	attempts := 0
	tr.local.DialContext = func(ctx context.Context, network, address string) (net.Conn, error) {
		if address != "127.0.0.1:8888" {
			t.Errorf("unexpected address %s", address)
		}
		attempts++
		return nil, errors.New("secret-proxy-error")
	}
	tr.direct.DialContext = func(context.Context, string, string) (net.Conn, error) {
		t.Error("direct fallback")
		return nil, errors.New("unexpected")
	}
	req, _ := http.NewRequest("GET", p.BaseURL+"/models", nil)
	_, err = tr.RoundTrip(req)
	if attempts != 1 || NetworkError(err) != errProxyConnect || strings.Contains(err.Error(), "secret") {
		t.Fatal("wrong proxy error", err)
	}
}
