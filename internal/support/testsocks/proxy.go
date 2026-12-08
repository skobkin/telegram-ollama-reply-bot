// Package testsocks is test support: a SOCKS5 proxy that can silently stop
// forwarding, and HTTP/2 endpoints behind it. Only tests import it.
package testsocks

import (
	"encoding/binary"
	"errors"
	"io"
	"net"
	"net/url"
	"strconv"
	"sync"
	"testing"
)

// Proxy is a minimal no-auth SOCKS5 CONNECT proxy whose traffic can be
// blackholed: bytes are silently dropped while every TCP connection stays
// open, which is how a wedged proxy looks to its client.
type Proxy struct {
	listener net.Listener
	wg       sync.WaitGroup

	mu           sync.Mutex
	down         bool
	closed       bool
	links        []*socksLink
	conns        []net.Conn
	accepted     int
	clientClosed chan struct{}
}

type socksLink struct {
	mu   sync.Mutex
	dead bool
}

func (l *socksLink) kill() {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.dead = true
}

func (l *socksLink) isDead() bool {
	l.mu.Lock()
	defer l.mu.Unlock()

	return l.dead
}

// New starts a proxy that lives as long as the test.
func New(t *testing.T) *Proxy {
	t.Helper()

	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}

	proxy := &Proxy{listener: listener, clientClosed: make(chan struct{}, 64)}
	proxy.wg.Add(1)
	go proxy.accept()
	t.Cleanup(proxy.close)

	return proxy
}

// URL is the proxy address for http.ProxyURL.
func (p *Proxy) URL() *url.URL {
	return &url.URL{Scheme: "socks5", Host: p.listener.Addr().String()}
}

// Blackhole kills every established connection for good (they stay open, but
// nothing is forwarded anymore) and leaves new handshakes unanswered.
func (p *Proxy) Blackhole() {
	p.mu.Lock()
	defer p.mu.Unlock()

	p.down = true
	for _, link := range p.links {
		link.kill()
	}
}

// Restore lets new connections work again. Connections killed by Blackhole
// stay dead, so only a client that redials recovers.
func (p *Proxy) Restore() {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.down = false
}

// ConnectionCount is the number of connections accepted so far.
func (p *Proxy) ConnectionCount() int {
	p.mu.Lock()
	defer p.mu.Unlock()

	return p.accepted
}

func (p *Proxy) close() {
	_ = p.listener.Close()

	p.mu.Lock()
	p.closed = true
	for _, conn := range p.conns {
		_ = conn.Close()
	}
	p.mu.Unlock()

	p.wg.Wait()
}

// ClientClosed receives once for each connection a client has closed.
func (p *Proxy) ClientClosed() <-chan struct{} {
	return p.clientClosed
}

// track registers a connection for teardown; it reports false when the proxy
// is already closing.
func (p *Proxy) track(conn net.Conn) bool {
	p.mu.Lock()
	defer p.mu.Unlock()

	if p.closed {
		_ = conn.Close()

		return false
	}
	p.conns = append(p.conns, conn)

	return true
}

func (p *Proxy) accept() {
	defer p.wg.Done()

	for {
		conn, err := p.listener.Accept()
		if err != nil {
			return
		}
		if !p.track(conn) {
			return
		}

		p.wg.Add(1)
		go p.serve(conn)
	}
}

func (p *Proxy) serve(client net.Conn) {
	defer p.wg.Done()
	defer func() { _ = client.Close() }()

	p.mu.Lock()
	p.accepted++
	down := p.down
	p.mu.Unlock()

	if down {
		// A stalled handshake: swallow whatever arrives, answer nothing.
		_, _ = io.Copy(io.Discard, client)
		p.noteClientClosed()

		return
	}

	target, err := socksHandshake(client)
	if err != nil {
		return
	}
	upstream, err := net.Dial("tcp", target)
	if err != nil || !p.track(upstream) {
		return
	}
	defer func() { _ = upstream.Close() }()

	if _, err := client.Write([]byte{5, 0, 0, 1, 0, 0, 0, 0, 0, 0}); err != nil {
		return
	}

	link := &socksLink{}
	p.mu.Lock()
	p.links = append(p.links, link)
	p.mu.Unlock()

	p.wg.Add(1)
	go func() {
		defer p.wg.Done()
		forward(client, upstream, link)
		// A dead link must not leak the upstream's close to the client.
		if !link.isDead() {
			_ = client.Close()
		}
	}()

	forward(upstream, client, link)
	p.noteClientClosed()
}

func (p *Proxy) noteClientClosed() {
	select {
	case p.clientClosed <- struct{}{}:
	default:
	}
}

func forward(dst io.Writer, src io.Reader, link *socksLink) {
	buffer := make([]byte, 32*1024)
	for {
		n, err := src.Read(buffer)
		if n > 0 && !link.isDead() {
			if _, writeErr := dst.Write(buffer[:n]); writeErr != nil {
				return
			}
		}
		if err != nil {
			return
		}
	}
}

// socksHandshake consumes the greeting and CONNECT request and returns the
// requested host:port.
func socksHandshake(conn net.Conn) (string, error) {
	greeting := make([]byte, 2)
	if _, err := io.ReadFull(conn, greeting); err != nil {
		return "", err
	}
	if _, err := io.ReadFull(conn, make([]byte, greeting[1])); err != nil {
		return "", err
	}
	if _, err := conn.Write([]byte{5, 0}); err != nil {
		return "", err
	}

	request := make([]byte, 4)
	if _, err := io.ReadFull(conn, request); err != nil {
		return "", err
	}

	var host string
	switch request[3] {
	case 1, 4:
		size := net.IPv4len
		if request[3] == 4 {
			size = net.IPv6len
		}
		ip := make(net.IP, size)
		if _, err := io.ReadFull(conn, ip); err != nil {
			return "", err
		}
		host = ip.String()
	case 3:
		length := make([]byte, 1)
		if _, err := io.ReadFull(conn, length); err != nil {
			return "", err
		}
		name := make([]byte, length[0])
		if _, err := io.ReadFull(conn, name); err != nil {
			return "", err
		}
		host = string(name)
	default:
		return "", errors.New("unsupported address type")
	}

	port := make([]byte, 2)
	if _, err := io.ReadFull(conn, port); err != nil {
		return "", err
	}

	return net.JoinHostPort(host, strconv.Itoa(int(binary.BigEndian.Uint16(port)))), nil
}
