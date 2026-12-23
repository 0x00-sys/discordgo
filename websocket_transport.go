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
	"strings"
	"sync"

	"github.com/gorilla/websocket"
)

// websocketWriteBufferPool lends write buffers to gateway and voice
// connections only while a message is being written. They idle between
// heartbeats, so a dedicated 4 KiB buffer per connection is mostly unused.
// Gorilla wants one pool per buffer size; it is only used with the default.
var websocketWriteBufferPool = &sync.Pool{}

// gatewayTLSSessions lets a connection resume the TLS session of an earlier
// one to the same host. That skips the server's certificates, the largest part
// of the client's work in a handshake.
var gatewayTLSSessions = tls.NewLRUClientSessionCache(0)

// sharesGatewayTLSSessions leaves out dialers with their own TLS settings, and
// those with a proxy or dial function, which may exist to keep bots apart: a
// resumed session tells the server that two connections share a client.
func sharesGatewayTLSSessions(dialer *websocket.Dialer) bool {
	if dialer.TLSClientConfig != nil {
		return false
	}
	return dialer == websocket.DefaultDialer ||
		(dialer.Proxy == nil && dialer.NetDial == nil && dialer.NetDialContext == nil && dialer.NetDialTLSContext == nil)
}

// dialsDirectly reports whether the default dialer uses no proxy for u.
func dialsDirectly(dialer *websocket.Dialer, u *url.URL) bool {
	if dialer.NetDial != nil || dialer.NetDialContext != nil || dialer.NetDialTLSContext != nil {
		return false
	}
	if dialer.Proxy == nil {
		return true
	}
	target := *u
	target.Scheme = map[string]string{"wss": "https", "ws": "http"}[u.Scheme]
	proxy, err := dialer.Proxy(&http.Request{Method: http.MethodGet, URL: &target, Host: u.Host, Header: http.Header{}})
	return err == nil && proxy == nil
}

// tlsConfigCache holds one client config per gateway host. Configs are never
// changed once stored.
type tlsConfigCache struct {
	mu      sync.Mutex
	configs map[string]*tls.Config
}

var gatewayTLSConfigs tlsConfigCache

func (c *tlsConfigCache) get(host string) *tls.Config {
	c.mu.Lock()
	defer c.mu.Unlock()
	config := c.configs[host]
	if config == nil {
		if c.configs == nil || len(c.configs) >= 64 {
			c.configs = map[string]*tls.Config{}
		}
		config = &tls.Config{ServerName: host, ClientSessionCache: gatewayTLSSessions}
		c.configs[host] = config
	}
	return config
}

// dialWebsocket cancels both dialing and the subsequent TLS/HTTP
// handshake. The pinned websocket dialer uses context for TCP dialing and
// deadlines, but does not close an established transport on cancellation.
func dialWebsocket(ctx context.Context, dialer *websocket.Dialer, endpoint string, header http.Header) (*websocket.Conn, error) {
	copyDialer := *dialer
	if copyDialer.WriteBufferPool == nil && copyDialer.WriteBufferSize == 0 {
		copyDialer.WriteBufferPool = websocketWriteBufferPool
	}
	sharesTLSSessions := sharesGatewayTLSSessions(dialer)
	if sharesTLSSessions {
		copyDialer.TLSClientConfig = &tls.Config{ClientSessionCache: gatewayTLSSessions}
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
	if u, err := url.Parse(endpoint); sharesTLSSessions && err == nil && dialsDirectly(dialer, u) {
		// Do the handshake here with one config for all connections to this
		// host. The websocket dialer would make each connection keep a clone.
		config := gatewayTLSConfigs.get(u.Hostname())
		copyDialer.Proxy = nil
		copyDialer.NetDialTLSContext = func(dialCtx context.Context, network, address string) (net.Conn, error) {
			conn, err := copyDialer.NetDialContext(dialCtx, network, address)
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
