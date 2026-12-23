package discordgo

import (
	"bufio"
	"context"
	"crypto/tls"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"reflect"
	"strings"
	"sync"

	"github.com/gorilla/websocket"
)

// websocketWriteBufferPool lends write buffers to gateway and voice
// connections only while a message is being written. They idle between
// heartbeats, so a dedicated 4 KiB buffer per connection is mostly unused.
// Gorilla wants one pool per buffer size; it is only used with the default.
var websocketWriteBufferPool = &sync.Pool{}

// tlsConfigCache holds one client config per host and port. A config is never
// changed once stored. It keeps the last TLS session of that address, which the
// next connection resumes: that skips the server's certificates, the largest
// part of the client's work in a handshake.
type tlsConfigCache struct {
	mu      sync.Mutex
	configs map[string]*tls.Config
}

var gatewayTLSConfigs tlsConfigCache

func (c *tlsConfigCache) get(u *url.URL) *tls.Config {
	c.mu.Lock()
	defer c.mu.Unlock()
	config := c.configs[u.Host]
	if config == nil {
		if c.configs == nil || len(c.configs) >= 64 {
			c.configs = map[string]*tls.Config{}
		}
		config = &tls.Config{ServerName: u.Hostname(), ClientSessionCache: tls.NewLRUClientSessionCache(1)}
		c.configs[u.Host] = config
	}
	return config
}

// dialsLikeDefault reports whether dialer connects the way an unchanged default
// dialer does. All others keep their connections apart: a resumed session tells
// the server that two connections share a client, and a proxy or dial function
// may exist to hide that.
func dialsLikeDefault(dialer *websocket.Dialer) bool {
	return dialer.TLSClientConfig == nil && dialer.NetDial == nil && dialer.NetDialContext == nil && dialer.NetDialTLSContext == nil &&
		(dialer.Proxy == nil || reflect.ValueOf(dialer.Proxy).Pointer() == reflect.ValueOf(http.ProxyFromEnvironment).Pointer())
}

// dialGateway is dialWebsocket for gateway connections, which share a TLS config
// per address when they use the default settings.
func dialGateway(ctx context.Context, dialer *websocket.Dialer, endpoint string, header http.Header) (*websocket.Conn, error) {
	u, err := url.Parse(endpoint)
	if err != nil || u.Scheme != "wss" || !dialsLikeDefault(dialer) {
		return dialWebsocket(ctx, dialer, endpoint, header)
	}
	config := gatewayTLSConfigs.get(u)
	copyDialer := *dialer
	copyDialer.TLSClientConfig = config
	target := *u
	target.Scheme = "https"
	if proxy, err := http.ProxyFromEnvironment(&http.Request{URL: &target}); dialer.Proxy == nil || (proxy == nil && err == nil) {
		// Do the handshake here. The websocket dialer would make every
		// connection keep its own copy of the config.
		copyDialer.Proxy = nil
		copyDialer.NetDialTLSContext = func(dialCtx context.Context, network, address string) (net.Conn, error) {
			conn, err := (&net.Dialer{}).DialContext(dialCtx, network, address)
			if err != nil {
				return nil, err
			}
			tlsConn := tls.Client(conn, config)
			if err = tlsConn.HandshakeContext(dialCtx); err != nil {
				_ = conn.Close()
				return nil, err
			}
			return tlsConn, nil
		}
	}
	return dialWebsocket(ctx, &copyDialer, endpoint, header)
}

// dialWebsocket cancels both dialing and the subsequent TLS/HTTP
// handshake. The pinned websocket dialer uses context for TCP dialing and
// deadlines, but does not close an established transport on cancellation.
func dialWebsocket(ctx context.Context, dialer *websocket.Dialer, endpoint string, header http.Header) (*websocket.Conn, error) {
	copyDialer := *dialer
	if copyDialer.WriteBufferPool == nil && copyDialer.WriteBufferSize == 0 {
		copyDialer.WriteBufferPool = websocketWriteBufferPool
	}
	var httpProxy bool
	if dialer.Proxy != nil {
		copyDialer.Proxy = func(req *http.Request) (*url.URL, error) {
			proxyURL, err := dialer.Proxy(req)
			httpProxy = proxyURL != nil && proxyURL.Scheme == "http"
			return proxyURL, err
		}
	}
	var stopClosing func() bool
	closeOnCancel := func(conn net.Conn, err error) (net.Conn, error) {
		if err == nil {
			// Use the caller's context: the websocket dialer cancels its own
			// handshake-timeout context even when a connection succeeds.
			stopClosing = context.AfterFunc(ctx, func() { _ = conn.Close() })
			if httpProxy {
				return &websocketProxyConn{Conn: conn}, nil
			}
		}
		return conn, err
	}
	copyDialer.NetDialContext = func(dialCtx context.Context, network, address string) (conn net.Conn, err error) {
		switch {
		case dialer.NetDialContext != nil:
			conn, err = dialer.NetDialContext(dialCtx, network, address)
		case dialer.NetDial != nil:
			conn, err = dialer.NetDial(network, address)
		default:
			conn, err = (&net.Dialer{}).DialContext(dialCtx, network, address)
		}
		return closeOnCancel(conn, err)
	}
	if dialer.NetDialTLSContext != nil {
		copyDialer.NetDialTLSContext = func(dialCtx context.Context, network, address string) (net.Conn, error) {
			return closeOnCancel(dialer.NetDialTLSContext(dialCtx, network, address))
		}
	}
	conn, _, err := copyDialer.DialContext(ctx, endpoint, header)
	if stopClosing != nil {
		stopClosing()
	}
	if ctx.Err() != nil {
		if conn != nil {
			_ = conn.Close()
		}
		return nil, ctx.Err()
	}
	return conn, err
}

// Gorilla indexes the reason phrase of rejected HTTP CONNECT responses without
// checking that it exists. Go's HTTP parser accepts a bare status code, so reject
// that error response before it reaches Gorilla. Successful tunnels pass through.
type websocketProxyConn struct {
	net.Conn
	readMu sync.Mutex
	reader io.Reader
}

func (c *websocketProxyConn) Read(p []byte) (int, error) {
	c.readMu.Lock()
	defer c.readMu.Unlock()
	if c.reader == nil {
		reader := bufio.NewReader(c.Conn)
		line, err := reader.ReadString('\n')
		if err != nil {
			return 0, err
		}
		_, status, _ := strings.Cut(strings.TrimRight(line, "\r\n"), " ")
		status = strings.TrimLeft(status, " ")
		if status != "200" && !strings.Contains(status, " ") {
			return 0, fmt.Errorf("invalid HTTP proxy response status: %q", status)
		}
		c.reader = io.MultiReader(strings.NewReader(line), reader)
	}
	return c.reader.Read(p)
}
