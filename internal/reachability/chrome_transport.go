package reachability

import (
	"bufio"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"sync"
	"time"

	utls "github.com/refraction-networking/utls"
	"golang.org/x/net/http/httpproxy"
	"golang.org/x/net/http2"
)

// The probe impersonates the same Chrome identity printed CLIs ship in
// chrome_profile.go.tmpl, so a probe pass predicts what the printed transport
// will see. TestChromeIdentityMatchesPrintedProfile keeps the two in step.
const (
	chromeMajor = "145"

	chromeUserAgent       = "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/" + chromeMajor + ".0.0.0 Safari/537.36"
	chromeAccept          = "text/html,application/xhtml+xml,application/xml;q=0.9,image/avif,image/webp,image/apng,*/*;q=0.8,application/signed-exchange;v=b3;q=0.7"
	chromeAcceptLanguage  = "en-US,en;q=0.9"
	chromeSecCHUA         = `"Not:A-Brand";v="99", "Google Chrome";v="` + chromeMajor + `", "Chromium";v="` + chromeMajor + `"`
	chromeSecCHUAMobile   = "?0"
	chromeSecCHUAPlatform = `"Windows"`

	// Chrome's flow-control windows exceed the 4 MiB the Go HTTP/2 stack
	// accepts, so they are deliberately left at stack defaults.
	chromeHeaderTableSize = 65536

	chromeIdleConnTimeout = 90 * time.Second
)

var chromeHelloID = utls.HelloChrome_Auto

var chromeALPN = []string{"h2", "http/1.1"}

var chromeHeaders = []struct{ name, value string }{
	{"User-Agent", chromeUserAgent},
	{"Accept", chromeAccept},
	{"Accept-Language", chromeAcceptLanguage},
	{"sec-ch-ua", chromeSecCHUA},
	{"sec-ch-ua-mobile", chromeSecCHUAMobile},
	{"sec-ch-ua-platform", chromeSecCHUAPlatform},
}

var errChromeNotH2 = errors.New("chrome transport: server did not negotiate h2")

// newChromeClient returns an *http.Client that presents Chrome's TLS
// ClientHello (via uTLS), speaks HTTP/2 when the server negotiates it and
// falls back to HTTP/1.1 otherwise, and sends Chrome's default headers.
// Certificate verification stays on.
func newChromeClient(timeout time.Duration) (*http.Client, error) {
	rt, err := newChromeTransport(timeout, nil)
	if err != nil {
		return nil, err
	}
	jar, err := cookiejar.New(nil)
	if err != nil {
		return nil, err
	}
	return &http.Client{
		Timeout:   timeout,
		Jar:       jar,
		Transport: chromeHeaderTripper{next: rt},
	}, nil
}

// chromeHeaderTripper clones the request because RoundTrippers must not mutate
// their input.
type chromeHeaderTripper struct {
	next http.RoundTripper
}

func (t chromeHeaderTripper) RoundTrip(req *http.Request) (*http.Response, error) {
	req = req.Clone(req.Context())
	if req.Header == nil {
		req.Header = http.Header{}
	}
	for _, h := range chromeHeaders {
		if req.Header.Get(h.name) == "" {
			req.Header.Set(h.name, h.value)
		}
	}
	return t.next.RoundTrip(req)
}

// chromeTransport tries HTTP/2 first and remembers hosts that only speak
// HTTP/1.1, so later requests to them skip the failed h2 attempt.
type chromeTransport struct {
	h2 *http2.Transport
	h1 *http.Transport

	mu      sync.Mutex
	h1Hosts map[string]bool
}

// newChromeTransport builds the Chrome round tripper. dial nil means the
// system roots and the environment's proxy settings.
func newChromeTransport(timeout time.Duration, dial *chromeDialOptions) (*chromeTransport, error) {
	base, ok := http.DefaultTransport.(*http.Transport)
	if !ok {
		return nil, errors.New("chrome transport: http.DefaultTransport is not *http.Transport")
	}
	h1 := base.Clone()
	// chromeDialTCP tunnels CONNECT itself so the Chrome ClientHello, not
	// crypto/tls, reaches the origin through a proxy.
	h1.Proxy = nil
	h1.ForceAttemptHTTP2 = false
	h1.TLSNextProto = map[string]func(string, *tls.Conn) http.RoundTripper{}
	h1.ResponseHeaderTimeout = timeout
	h1.DialTLSContext = func(ctx context.Context, _, addr string) (net.Conn, error) {
		return chromeDialTLS(ctx, addr, []string{"http/1.1"}, dial)
	}
	h2 := &http2.Transport{
		DialTLSContext: func(ctx context.Context, _, addr string, _ *tls.Config) (net.Conn, error) {
			return chromeDialH2(ctx, addr, dial)
		},
		MaxEncoderHeaderTableSize: chromeHeaderTableSize,
		MaxDecoderHeaderTableSize: chromeHeaderTableSize,
		IdleConnTimeout:           chromeIdleConnTimeout,
	}
	return &chromeTransport{h2: h2, h1: h1, h1Hosts: map[string]bool{}}, nil
}

func (t *chromeTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if req.URL.Scheme != "https" {
		return t.h1.RoundTrip(req)
	}
	host := req.URL.Host
	t.mu.Lock()
	useH1 := t.h1Hosts[host]
	t.mu.Unlock()
	if useH1 {
		return t.h1.RoundTrip(req)
	}
	resp, err := t.h2.RoundTrip(req)
	if !errors.Is(err, errChromeNotH2) {
		return resp, err
	}
	t.mu.Lock()
	t.h1Hosts[host] = true
	t.mu.Unlock()
	return t.h1.RoundTrip(req)
}

// chromeDialOptions overrides the verification pool, TLS server name, and
// proxy selection. Zero fields keep the system roots, the dialed host, and
// the environment's proxy settings.
type chromeDialOptions struct {
	pool       *x509.CertPool
	serverName string
	proxy      func(*url.URL) (*url.URL, error)
}

// proxyFunc reads the environment on each dial so HTTPS_PROXY and NO_PROXY
// changes apply without rebuilding the client.
func (d *chromeDialOptions) proxyFunc() func(*url.URL) (*url.URL, error) {
	if d != nil && d.proxy != nil {
		return d.proxy
	}
	return httpproxy.FromEnvironment().ProxyFunc()
}

func chromeDialH2(ctx context.Context, addr string, dial *chromeDialOptions) (net.Conn, error) {
	conn, err := chromeDialTLS(ctx, addr, chromeALPN, dial)
	if err != nil {
		return nil, err
	}
	if proto := conn.ConnectionState().NegotiatedProtocol; proto != "h2" {
		_ = conn.Close()
		return nil, fmt.Errorf("%w (got %q)", errChromeNotH2, proto)
	}
	return conn, nil
}

func chromeDialTLS(ctx context.Context, addr string, alpn []string, dial *chromeDialOptions) (*utls.UConn, error) {
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		return nil, err
	}
	raw, err := chromeDialTCP(ctx, addr, dial)
	if err != nil {
		return nil, err
	}
	spec, err := utls.UTLSIdToSpec(chromeHelloID)
	if err != nil {
		_ = raw.Close()
		return nil, err
	}
	for _, ext := range spec.Extensions {
		if a, ok := ext.(*utls.ALPNExtension); ok {
			a.AlpnProtocols = alpn
		}
	}
	cfg := &utls.Config{ServerName: host}
	if dial != nil {
		cfg.RootCAs = dial.pool
		if dial.serverName != "" {
			cfg.ServerName = dial.serverName
		}
	}
	conn := utls.UClient(raw, cfg, utls.HelloCustom)
	if err := conn.ApplyPreset(&spec); err != nil {
		_ = raw.Close()
		return nil, err
	}
	if err := conn.HandshakeContext(ctx); err != nil {
		_ = raw.Close()
		return nil, err
	}
	return conn, nil
}

func chromeDialTCP(ctx context.Context, addr string, dial *chromeDialOptions) (net.Conn, error) {
	var dialer net.Dialer
	proxyURL, err := dial.proxyFunc()(&url.URL{Scheme: "https", Host: addr})
	if err != nil {
		return nil, err
	}
	if proxyURL == nil {
		return dialer.DialContext(ctx, "tcp", addr)
	}
	switch proxyURL.Scheme {
	case "http", "https":
	default:
		return nil, fmt.Errorf("chrome transport: unsupported proxy scheme %q", proxyURL.Scheme)
	}
	proxyAddr := proxyURL.Host
	if _, _, err := net.SplitHostPort(proxyAddr); err != nil {
		port := "80"
		if proxyURL.Scheme == "https" {
			port = "443"
		}
		proxyAddr = net.JoinHostPort(proxyAddr, port)
	}
	conn, err := dialer.DialContext(ctx, "tcp", proxyAddr)
	if err != nil {
		return nil, err
	}
	if proxyURL.Scheme == "https" {
		host, _, splitErr := net.SplitHostPort(proxyAddr)
		if splitErr != nil {
			_ = conn.Close()
			return nil, splitErr
		}
		tlsConn := tls.Client(conn, &tls.Config{ServerName: host})
		if err := tlsConn.HandshakeContext(ctx); err != nil {
			_ = conn.Close()
			return nil, err
		}
		conn = tlsConn
	}
	br, err := chromeProxyCONNECT(ctx, conn, addr, proxyURL)
	if err != nil {
		_ = conn.Close()
		return nil, err
	}
	return &chromePrefixedConn{Conn: conn, r: br}, nil
}

func chromeProxyCONNECT(ctx context.Context, conn net.Conn, addr string, proxyURL *url.URL) (*bufio.Reader, error) {
	var mu sync.Mutex
	armed := true
	stop := context.AfterFunc(ctx, func() {
		mu.Lock()
		defer mu.Unlock()
		if armed {
			_ = conn.SetDeadline(time.Now())
		}
	})
	defer func() {
		stop()
		mu.Lock()
		armed = false
		_ = conn.SetDeadline(time.Time{})
		mu.Unlock()
	}()
	if deadline, ok := ctx.Deadline(); ok {
		if err := conn.SetDeadline(deadline); err != nil {
			return nil, err
		}
	}
	connect := &http.Request{
		Method: http.MethodConnect,
		URL:    &url.URL{Opaque: addr},
		Host:   addr,
		Header: http.Header{},
	}
	if user := proxyURL.User; user != nil {
		password, _ := user.Password()
		connect.Header.Set("Proxy-Authorization", "Basic "+base64.StdEncoding.EncodeToString([]byte(user.Username()+":"+password)))
	}
	if err := connect.Write(conn); err != nil {
		return nil, err
	}
	br := bufio.NewReader(conn)
	resp, err := http.ReadResponse(br, connect)
	if err != nil {
		return nil, err
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("chrome transport: proxy CONNECT returned %s", resp.Status)
	}
	return br, nil
}

// chromePrefixedConn keeps bytes the CONNECT response reader already buffered,
// which would otherwise be dropped if the raw TCP conn were returned.
type chromePrefixedConn struct {
	net.Conn
	r *bufio.Reader
}

func (c *chromePrefixedConn) Read(p []byte) (int, error) {
	return c.r.Read(p)
}
