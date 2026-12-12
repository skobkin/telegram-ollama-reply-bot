package httpserver

import (
	"fmt"
	"net"
)

// LoopbackAddrs turns a listen address into the addresses a health check in
// the same container can dial, in the order to try them. An empty or IPv4
// unspecified host (0.0.0.0) is dialed as 127.0.0.1. An IPv6 unspecified host
// (::, in any spelling) is a dual-stack wildcard that also serves IPv4, but a
// container may have no IPv6 loopback, so it is dialed as [::1] and then as
// 127.0.0.1. Any other host is kept as is.
func LoopbackAddrs(listen string) ([]string, error) {
	host, port, err := net.SplitHostPort(listen)
	if err != nil {
		return nil, fmt.Errorf("listen address %q: %w", listen, err)
	}

	if host == "" {
		return []string{net.JoinHostPort("127.0.0.1", port)}, nil
	}

	ip := net.ParseIP(host)
	switch {
	case ip == nil || !ip.IsUnspecified():
		return []string{net.JoinHostPort(host, port)}, nil
	case ip.To4() != nil:
		return []string{net.JoinHostPort("127.0.0.1", port)}, nil
	default:
		return []string{net.JoinHostPort("::1", port), net.JoinHostPort("127.0.0.1", port)}, nil
	}
}
