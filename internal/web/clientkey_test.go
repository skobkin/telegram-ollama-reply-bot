package web

import (
	"net/http"
	"net/http/httptest"
	"net/netip"
	"testing"
)

func prefixes(t *testing.T, list ...string) []netip.Prefix {
	t.Helper()

	out := make([]netip.Prefix, 0, len(list))
	for _, s := range list {
		out = append(out, netip.MustParsePrefix(s))
	}

	return out
}

func TestClientKey(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		remote  string
		xff     []string // one entry per header line
		trusted []string
		want    string
	}{
		{
			name:   "no trusted proxies configured ignores the header",
			remote: "192.0.2.10:4321",
			xff:    []string{"203.0.113.7"},
			want:   "192.0.2.10",
		},
		{
			name:    "untrusted peer with a spoofed header",
			remote:  "192.0.2.10:4321",
			xff:     []string{"203.0.113.7"},
			trusted: []string{"10.0.0.0/8"},
			want:    "192.0.2.10",
		},
		{
			name:    "trusted peer, client behind a spoofed left entry",
			remote:  "10.0.0.1:4321",
			xff:     []string{"6.6.6.6, 203.0.113.7"},
			trusted: []string{"10.0.0.1/32"},
			want:    "203.0.113.7",
		},
		{
			name:    "two trusted hops",
			remote:  "10.0.0.1:4321",
			xff:     []string{"203.0.113.7, 10.0.0.2"},
			trusted: []string{"10.0.0.0/8"},
			want:    "203.0.113.7",
		},
		{
			name:    "spoofed left entry before two trusted hops",
			remote:  "10.0.0.1:4321",
			xff:     []string{"6.6.6.6, 203.0.113.7, 10.0.0.2"},
			trusted: []string{"10.0.0.0/8"},
			want:    "203.0.113.7",
		},
		{
			name:    "every hop trusted gives the leftmost",
			remote:  "10.0.0.1:4321",
			xff:     []string{"10.0.0.9, 10.0.0.2"},
			trusted: []string{"10.0.0.0/8"},
			want:    "10.0.0.9",
		},
		{
			name:    "malformed rightmost entry gives the peer",
			remote:  "10.0.0.1:4321",
			xff:     []string{"203.0.113.7, not-an-ip"},
			trusted: []string{"10.0.0.0/8"},
			want:    "10.0.0.1",
		},
		{
			name:    "malformed entry behind a trusted hop gives the peer",
			remote:  "10.0.0.1:4321",
			xff:     []string{"garbage, 10.0.0.2"},
			trusted: []string{"10.0.0.0/8"},
			want:    "10.0.0.1",
		},
		{
			name:    "empty rightmost entry gives the peer",
			remote:  "10.0.0.1:4321",
			xff:     []string{"203.0.113.7,"},
			trusted: []string{"10.0.0.0/8"},
			want:    "10.0.0.1",
		},
		{
			name:    "no header gives the peer",
			remote:  "10.0.0.1:4321",
			trusted: []string{"10.0.0.0/8"},
			want:    "10.0.0.1",
		},
		{
			name:    "empty header gives the peer",
			remote:  "10.0.0.1:4321",
			xff:     []string{""},
			trusted: []string{"10.0.0.0/8"},
			want:    "10.0.0.1",
		},
		{
			name:    "header split over two lines",
			remote:  "10.0.0.1:4321",
			xff:     []string{"6.6.6.6", "203.0.113.7, 10.0.0.2"},
			trusted: []string{"10.0.0.0/8"},
			want:    "203.0.113.7",
		},
		{
			name:    "a later line is the rightmost",
			remote:  "10.0.0.1:4321",
			xff:     []string{"203.0.113.7", "198.51.100.9"},
			trusted: []string{"10.0.0.0/8"},
			want:    "198.51.100.9",
		},
		{
			name:    "ipv4-mapped peer matches an ipv4 range",
			remote:  "[::ffff:10.0.0.1]:1234",
			xff:     []string{"203.0.113.7"},
			trusted: []string{"10.0.0.0/8"},
			want:    "203.0.113.7",
		},
		{
			name:    "ipv4-mapped client is normalized",
			remote:  "10.0.0.1:1234",
			xff:     []string{"::ffff:203.0.113.7"},
			trusted: []string{"10.0.0.0/8"},
			want:    "203.0.113.7",
		},
		{
			name:    "ipv6 client",
			remote:  "10.0.0.1:1234",
			xff:     []string{"2001:DB8::1"},
			trusted: []string{"10.0.0.0/8"},
			want:    "2001:db8::/64",
		},
		{
			name:    "ipv6 proxy chain",
			remote:  "[fd00::1]:1234",
			xff:     []string{"2001:db8::7, fd00::2"},
			trusted: []string{"fd00::/8"},
			want:    "2001:db8::/64",
		},
		{
			name:    "zone of the client is dropped",
			remote:  "10.0.0.1:1234",
			xff:     []string{"fe80::1%eth0"},
			trusted: []string{"10.0.0.0/8"},
			want:    "fe80::/64",
		},
		{
			name:    "entry with a port is malformed",
			remote:  "10.0.0.1:1234",
			xff:     []string{"203.0.113.7:51234"},
			trusted: []string{"10.0.0.0/8"},
			want:    "10.0.0.1",
		},
		{
			name:    "bracketed entry is malformed",
			remote:  "10.0.0.1:1234",
			xff:     []string{"[2001:db8::1]"},
			trusted: []string{"10.0.0.0/8"},
			want:    "10.0.0.1",
		},
		{
			name:    "bracketed entry with a port is malformed",
			remote:  "10.0.0.1:1234",
			xff:     []string{"[2001:db8::1]:51234"},
			trusted: []string{"10.0.0.0/8"},
			want:    "10.0.0.1",
		},
		{
			name:   "ipv6 peer without a proxy is keyed by its /64",
			remote: "[2001:db8:1:2:3:4:5:6]:1234",
			want:   "2001:db8:1:2::/64",
		},
		{
			name:    "ipv6 peer behind a malformed header is keyed by its /64",
			remote:  "[fd00:1:2:3:4::9]:1234",
			xff:     []string{"nope"},
			trusted: []string{"fd00::/8"},
			want:    "fd00:1:2:3::/64",
		},
		{
			name:   "peer without a port",
			remote: "192.0.2.10",
			want:   "192.0.2.10",
		},
		{
			name:    "peer that is not an address is returned as is",
			remote:  "@",
			xff:     []string{"203.0.113.7"},
			trusted: []string{"10.0.0.0/8"},
			want:    "@",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			r := httptest.NewRequest(http.MethodGet, "/auth/callback", nil)
			r.RemoteAddr = tc.remote

			for _, line := range tc.xff {
				r.Header.Add("X-Forwarded-For", line)
			}

			// Other forwarding headers are never read.
			r.Header.Set("X-Real-IP", "6.6.6.7")
			r.Header.Set("Forwarded", "for=6.6.6.8")

			if got := clientKey(r, prefixes(t, tc.trusted...)); got != tc.want {
				t.Fatalf("clientKey = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestClientKeyGroupsIPv6ClientsByPrefix(t *testing.T) {
	t.Parallel()

	trusted := prefixes(t, "10.0.0.0/8")

	key := func(client string) string {
		r := httptest.NewRequest(http.MethodGet, "/auth/callback", nil)
		r.RemoteAddr = "10.0.0.1:1234"
		r.Header.Set("X-Forwarded-For", client)

		return clientKey(r, trusted)
	}

	if a, b := key("2001:db8:1:2::1"), key("2001:db8:1:2:ffff::9"); a != b {
		t.Errorf("two addresses of one /64 got keys %q and %q, want one", a, b)
	}

	if a, b := key("2001:db8:1:2::1"), key("2001:db8:1:3::1"); a == b {
		t.Errorf("different /64s share the key %q", a)
	}

	if a, b := key("203.0.113.7"), key("203.0.113.8"); a == b {
		t.Errorf("different IPv4 addresses share the key %q", a)
	}
}
