package ipwho

import (
	"net/netip"
	"strings"
)

// Private, local and reserved ranges have no location, and asking about them
// still uses a lookup, so these are not sent.
var notPublic = func() []netip.Prefix {
	var prefixes []netip.Prefix
	for _, p := range []string{
		"0.0.0.0/8", "10.0.0.0/8", "100.64.0.0/10", "127.0.0.0/8",
		"169.254.0.0/16", "172.16.0.0/12", "192.168.0.0/16",
		"192.0.0.0/24", "192.0.2.0/24", "198.18.0.0/15", "198.51.100.0/24",
		"203.0.113.0/24", "224.0.0.0/4", "240.0.0.0/4",
		"::/128", "::1/128", "64:ff9b::/96", "2001:db8::/32",
		"fc00::/7", "fe80::/10", "ff00::/8",
	} {
		prefixes = append(prefixes, netip.MustParsePrefix(p))
	}
	return prefixes
}()

// publicAddr reads a public IP address, or reports that there is none.
func publicAddr(value string) (netip.Addr, bool) {
	s := strings.TrimSpace(value)
	// Some load balancers add a port: 203.0.113.7:5555 or [2001:db8::1]:5555.
	if rest, bracketed := strings.CutPrefix(s, "["); bracketed {
		host, after, closed := strings.Cut(rest, "]")
		if !closed || (after != "" && !isPort(after)) {
			return netip.Addr{}, false
		}
		s = host
	} else if host, port, found := strings.Cut(s, ":"); found && strings.Contains(host, ".") && isPort(":"+port) {
		s = host
	}
	s, _, _ = strings.Cut(s, "%") // zone ID

	addr, err := netip.ParseAddr(s)
	if err != nil {
		return netip.Addr{}, false
	}
	// An IPv4 address written as IPv6, in any spelling, is looked up as IPv4.
	addr = addr.Unmap()
	for _, prefix := range notPublic {
		if prefix.Contains(addr) {
			return netip.Addr{}, false
		}
	}
	return addr, true
}

// isPort reports whether s is a colon followed by digits.
func isPort(s string) bool {
	digits, ok := strings.CutPrefix(s, ":")
	return ok && digits != "" && strings.Trim(digits, "0123456789") == ""
}

// cacheKey keeps IPv4 addresses one by one, and IPv6 addresses by their /64,
// the block one connection usually gets, so a visitor who changes address
// inside it doesn't use up a lookup each time.
func cacheKey(addr netip.Addr) string {
	if addr.Is4() {
		return addr.String()
	}
	return netip.PrefixFrom(addr, 64).Masked().String()
}
