package reachability

import (
	"bufio"
	"context"
	"encoding/base64"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type proxyMode int

const (
	proxyTunnel proxyMode = iota
	proxyReject
	proxyStall
)

// connectProxy is a local HTTP proxy that answers CONNECT by tunnelling to
// the requested address, rejecting with 407, or never answering.
type connectProxy struct {
	ln   net.Listener
	mode proxyMode

	mu       sync.Mutex
	requests []*http.Request
	conns    []net.Conn
}

func startConnectProxy(t *testing.T, mode proxyMode) *connectProxy {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	p := &connectProxy{ln: ln, mode: mode}
	var wg sync.WaitGroup
	wg.Go(func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			p.track(c)
			wg.Go(func() { p.handle(c) })
		}
	})
	t.Cleanup(func() {
		_ = ln.Close()
		p.mu.Lock()
		for _, c := range p.conns {
			_ = c.Close()
		}
		p.mu.Unlock()
		wg.Wait()
	})
	return p
}

func (p *connectProxy) track(c net.Conn) {
	p.mu.Lock()
	p.conns = append(p.conns, c)
	p.mu.Unlock()
}

func (p *connectProxy) url(userinfo *url.Userinfo) *url.URL {
	return &url.URL{Scheme: "http", Host: p.ln.Addr().String(), User: userinfo}
}

func (p *connectProxy) seen() []*http.Request {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]*http.Request(nil), p.requests...)
}

func (p *connectProxy) handle(c net.Conn) {
	defer func() { _ = c.Close() }()
	if p.mode == proxyStall {
		_, _ = io.Copy(io.Discard, c)
		return
	}
	br := bufio.NewReader(c)
	req, err := http.ReadRequest(br)
	if err != nil {
		return
	}
	p.mu.Lock()
	p.requests = append(p.requests, req)
	p.mu.Unlock()
	if p.mode == proxyReject || req.Method != http.MethodConnect {
		_, _ = fmt.Fprintf(c, "HTTP/1.1 407 Proxy Authentication Required\r\nContent-Length: 0\r\n\r\n")
		return
	}
	up, err := net.Dial("tcp", req.Host)
	if err != nil {
		_, _ = fmt.Fprintf(c, "HTTP/1.1 502 Bad Gateway\r\nContent-Length: 0\r\n\r\n")
		return
	}
	p.track(up)
	defer func() { _ = up.Close() }()
	if _, err := fmt.Fprintf(c, "HTTP/1.1 200 Connection established\r\n\r\n"); err != nil {
		return
	}
	done := make(chan struct{})
	go func() {
		_, _ = io.Copy(up, br)
		_ = up.Close()
		close(done)
	}()
	_, _ = io.Copy(c, up)
	_ = c.Close()
	<-done
}

func fixedProxy(u *url.URL) func(*url.URL) (*url.URL, error) {
	return func(*url.URL) (*url.URL, error) { return u, nil }
}

func TestChromeTransport_TunnelsThroughConnectProxy(t *testing.T) {
	cases := []struct {
		name     string
		userinfo *url.Userinfo
		wantAuth string
	}{
		{name: "no credentials"},
		{
			name:     "credentials from proxy URL",
			userinfo: url.UserPassword("probe", "s3cret"),
			wantAuth: "Basic " + base64.StdEncoding.EncodeToString([]byte("probe:s3cret")),
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			srv, dial := tlsTestServer(t, true, func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(http.StatusNoContent)
			})
			proxy := startConnectProxy(t, proxyTunnel)
			dial.proxy = fixedProxy(proxy.url(tc.userinfo))
			client, _ := chromeTestClient(t, dial)

			resp, err := client.Get(srv.URL)
			require.NoError(t, err)
			_ = resp.Body.Close()
			assert.Equal(t, http.StatusNoContent, resp.StatusCode)
			assert.Equal(t, 2, resp.ProtoMajor, "h2 must negotiate end to end through the tunnel")

			seen := proxy.seen()
			require.Len(t, seen, 1)
			assert.Equal(t, http.MethodConnect, seen[0].Method)
			assert.Equal(t, srv.Listener.Addr().String(), seen[0].Host)
			assert.Equal(t, tc.wantAuth, seen[0].Header.Get("Proxy-Authorization"))
		})
	}
}

func TestChromeTransport_RejectedConnectIsAnError(t *testing.T) {
	srv, dial := tlsTestServer(t, true, func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	})
	proxy := startConnectProxy(t, proxyReject)
	dial.proxy = fixedProxy(proxy.url(nil))
	client, _ := chromeTestClient(t, dial)

	resp, err := client.Get(srv.URL)
	if resp != nil {
		_ = resp.Body.Close()
	}
	require.Error(t, err)
	assert.Contains(t, err.Error(), "proxy CONNECT returned 407")
	seen := proxy.seen()
	require.Len(t, seen, 1, "a rejected CONNECT is final; only an h2 negotiation miss falls back to HTTP/1.1")
	assert.Equal(t, http.MethodConnect, seen[0].Method)
}

func TestChromeDialTCP_CancelsWhileProxyStalls(t *testing.T) {
	proxy := startConnectProxy(t, proxyStall)
	dial := &chromeDialOptions{proxy: fixedProxy(proxy.url(nil))}

	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	start := time.Now()
	conn, err := chromeDialTCP(ctx, "origin.test:443", dial)
	if conn != nil {
		_ = conn.Close()
	}
	require.Error(t, err)
	assert.Less(t, time.Since(start), 5*time.Second, "a stalled CONNECT must end when the context does")
}

func TestChromeDialTCP_RejectsUnsupportedProxyScheme(t *testing.T) {
	dial := &chromeDialOptions{proxy: fixedProxy(&url.URL{Scheme: "socks5", Host: "127.0.0.1:1"})}
	_, err := chromeDialTCP(context.Background(), "origin.test:443", dial)
	require.Error(t, err)
	assert.Contains(t, err.Error(), `unsupported proxy scheme "socks5"`)
}

func TestChromeDialOptions_ProxyFuncHonorsEnvironment(t *testing.T) {
	clearProxyEnv(t)
	t.Setenv("HTTPS_PROXY", "http://proxy.test:3128")
	t.Setenv("NO_PROXY", "bypass.test")

	var nilOpts *chromeDialOptions
	for _, tc := range []struct {
		addr string
		want string
	}{
		{addr: "origin.test:443", want: "http://proxy.test:3128"},
		{addr: "bypass.test:443"},
		{addr: "api.bypass.test:443"},
		{addr: "127.0.0.1:443"},
	} {
		got, err := nilOpts.proxyFunc()(&url.URL{Scheme: "https", Host: tc.addr})
		require.NoError(t, err, tc.addr)
		if tc.want == "" {
			assert.Nil(t, got, "%s must bypass the proxy", tc.addr)
			continue
		}
		require.NotNil(t, got, tc.addr)
		assert.Equal(t, tc.want, got.String(), tc.addr)
	}

	injected := &url.URL{Scheme: "http", Host: "injected.test:8080"}
	got, err := (&chromeDialOptions{proxy: fixedProxy(injected)}).proxyFunc()(&url.URL{Scheme: "https", Host: "bypass.test:443"})
	require.NoError(t, err)
	assert.Equal(t, injected, got, "an injected proxy func replaces the environment lookup")
}
