package fetch

import (
	"bytes"
	"fmt"
	"net"
	"strings"

	"golang.org/x/net/idna"
)

// policy is the deny-by-default network policy applied to every connection
// the fetcher makes. It blocks the non-public IP ranges that make SSRF
// possible (loopback, private, link-local, cloud metadata, CGNAT, multicast,
// unspecified, broadcast and other special-use addresses) plus
// operator-added CIDR ranges and domains. There is deliberately no
// allow-list: DENY_* settings extend the built-in ranges, they never replace
// them.
type policy struct {
	deniedRanges []*net.IPNet
	denyDomains  []string
}

// defaultDeniedRanges returns the built-in blocked ranges. Everything listed
// here is unreachable for fetched URLs even when DNS or a redirect points at
// it, unless a proxy carries the connection (see fetcher.go for the proxy
// tradeoff and its follow-up issue).
func defaultDeniedRanges() []*net.IPNet {
	cidrs := []string{
		// IPv4 loopback, private (RFC 1918), link-local (RFC 3927, includes
		// cloud metadata endpoints), CGNAT (RFC 6598), this-network,
		// limited broadcast.
		"127.0.0.0/8",
		"10.0.0.0/8",
		"172.16.0.0/12",
		"192.168.0.0/16",
		"169.254.0.0/16",
		"100.64.0.0/10",
		"0.0.0.0/8",
		"255.255.255.255/32",
		// IPv4 multicast.
		"224.0.0.0/4",
		// IPv4 IETF protocol assignments, benchmarking, reserved.
		"192.0.0.0/24",
		"198.18.0.0/15",
		"240.0.0.0/4",
		// IPv6 loopback, link-local, unique-local, multicast, unspecified.
		"::1/128",
		"fe80::/10",
		"fc00::/7",
		"ff00::/8",
		"::/128",
		// IPv6 forms that carry an IPv4 address and have no place in public
		// fetching: deprecated IPv4-compatible, Teredo, local-use NAT64
		// (RFC 8215). Well-known NAT64 and 6to4 are checked by the address
		// they embed instead, see embeddedIPv4.
		"::/96",
		"2001::/32",
		"64:ff9b:1::/48",
	}

	ranges := make([]*net.IPNet, 0, len(cidrs))
	for _, cidr := range cidrs {
		_, parsed, err := net.ParseCIDR(cidr)
		if err != nil {
			// Unreachable: the literals above are compile-time constants.
			panic(fmt.Sprintf("fetch: builtin cidr %q does not parse: %v", cidr, err))
		}
		ranges = append(ranges, parsed)
	}

	return ranges
}

// parseCIDRs parses operator-provided CIDR strings ("203.0.113.0/24",
// "2001:db8::/32", or bare addresses) into networks. An invalid entry is an
// error so configuration mistakes refuse the boot instead of silently not
// applying.
func parseCIDRs(raw []string) ([]*net.IPNet, error) {
	if len(raw) == 0 {
		return nil, nil
	}

	ranges := make([]*net.IPNet, 0, len(raw))
	for _, entry := range raw {
		entry = strings.TrimSpace(entry)
		if entry == "" {
			continue
		}

		// Bare addresses are accepted as /32 or /128 ranges for convenience.
		if !strings.Contains(entry, "/") {
			if strings.Contains(entry, ":") {
				entry += "/128"
			} else {
				entry += "/32"
			}
		}

		_, parsed, err := net.ParseCIDR(entry)
		if err != nil {
			return nil, err
		}
		ranges = append(ranges, parsed)
	}

	return ranges, nil
}

// allowedIP reports whether a resolved address may be dialed. IPv4-mapped
// IPv6 addresses (::ffff:127.0.0.1) are normalized to their 4-byte form first
// so they match the IPv4 ranges they really belong to; NAT64 and 6to4
// addresses must pass both as written and as the IPv4 address they lead to.
// Anything unparseable or empty is denied (fail closed).
func (p *policy) allowedIP(ip net.IP) bool {
	if ip == nil {
		return false
	}

	// To4() maps only IPv4-mapped addresses to the 4-byte representation;
	// every other IPv6 address, IPv4-compatible ones included, stays 16 bytes.
	if v4 := ip.To4(); v4 != nil {
		ip = v4
	}

	for _, denied := range p.deniedRanges {
		if denied.Contains(ip) {
			return false
		}
	}

	if v4 := embeddedIPv4(ip); v4 != nil {
		return p.allowedIP(v4)
	}

	return true
}

// embeddedIPv4 returns the IPv4 address a translating network delivers an
// IPv6 address to: the well-known NAT64 prefix 64:ff9b::/96 (RFC 6052) and
// 6to4 2002::/16 (RFC 3056). Other addresses give nil. These prefixes are not
// denied outright because a host behind DNS64 reaches every IPv4-only site
// through the first one.
func embeddedIPv4(ip net.IP) net.IP {
	if len(ip) != net.IPv6len {
		return nil
	}

	switch {
	case bytes.HasPrefix(ip, nat64Prefix):
		return net.IPv4(ip[12], ip[13], ip[14], ip[15])
	case ip[0] == 0x20 && ip[1] == 0x02:
		return net.IPv4(ip[2], ip[3], ip[4], ip[5])
	}

	return nil
}

// nat64Prefix is the 96-bit well-known NAT64 prefix.
var nat64Prefix = []byte{0x00, 0x64, 0xff, 0x9b, 0, 0, 0, 0, 0, 0, 0, 0}

// allowedHostname reports whether a URL host may be requested, without any
// DNS lookup. IP-literal hosts are checked against the IP ranges, also after
// IDNA mapping (full-width digits). Names are lowercased, converted to their
// ASCII form, and refused when they can only mean something local (see
// localHostname) or match the configured deny list on domain boundaries
// ("example.org" denies "sub.example.org" but not "notexample.org").
// Hostnames that cannot be converted are denied (fail closed).
func (p *policy) allowedHostname(host string) bool {
	host = strings.TrimRight(strings.ToLower(strings.TrimSpace(host)), ".")
	if host == "" {
		return false
	}

	// IP literals never reach the name rules.
	if ip := net.ParseIP(host); ip != nil {
		return p.allowedIP(ip)
	}

	host, ok := asciiHostname(host)
	if !ok {
		return false
	}
	if ip := net.ParseIP(host); ip != nil {
		return p.allowedIP(ip)
	}
	if localHostname(host) {
		return false
	}

	for _, denied := range p.denyDomains {
		denied = strings.TrimSuffix(strings.ToLower(strings.TrimSpace(denied)), ".")
		if denied == "" {
			continue
		}
		// Deny entries may be written in Unicode form; both sides are
		// compared in their ASCII (punycode) representation.
		deniedASCII, err := idna.Lookup.ToASCII(denied)
		if err == nil && deniedASCII != "" {
			denied = strings.TrimSuffix(strings.ToLower(deniedASCII), ".")
		}
		if host == denied || strings.HasSuffix(host, "."+denied) {
			return false
		}
	}

	return true
}

// asciiHostname maps a host to the lowercase ASCII form without trailing dots
// that it is dialed or looked up as.
func asciiHostname(host string) (string, bool) {
	ascii, err := idna.Lookup.ToASCII(host)
	if err != nil {
		return "", false
	}
	ascii = strings.TrimRight(strings.ToLower(ascii), ".")

	return ascii, ascii != ""
}

// localSuffixes are the domains reserved for names that only exist on the
// local host or network.
var localSuffixes = []string{"localhost", "local", "internal", "home.arpa"}

// localHostname reports whether a normalized, non-IP host name can only lead
// to a local destination: a single label (completed by the resolver's search
// domains), a local-only suffix, or a numeric last label, which resolvers may
// read as a shorthand, octal or hexadecimal IPv4 address ("127.1").
func localHostname(host string) bool {
	lastDot := strings.LastIndexByte(host, '.')
	if lastDot < 0 || numericLabel(host[lastDot+1:]) {
		return true
	}

	for _, suffix := range localSuffixes {
		if host == suffix || strings.HasSuffix(host, "."+suffix) {
			return true
		}
	}

	return false
}

// numericLabel reports whether a lowercase label is a decimal number or a
// 0x-prefixed hexadecimal one.
func numericLabel(label string) bool {
	digits := "0123456789"
	if hex, ok := strings.CutPrefix(label, "0x"); ok {
		label, digits = hex, digits+"abcdef"
		if label == "" {
			return true
		}
	}

	return label != "" && strings.Trim(label, digits) == ""
}
