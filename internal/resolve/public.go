package resolve

import (
	"fmt"
	"net"
	"net/netip"
	"strings"
)

// nonPublic lists ranges that netip's predicates do not already cover.
var nonPublic = []netip.Prefix{
	netip.MustParsePrefix("0.0.0.0/8"),          // "this network"
	netip.MustParsePrefix("100.64.0.0/10"),      // CGNAT shared address space
	netip.MustParsePrefix("192.0.0.0/24"),       // IETF protocol assignments
	netip.MustParsePrefix("198.18.0.0/15"),      // benchmarking
	netip.MustParsePrefix("240.0.0.0/4"),        // reserved, incl. broadcast
	netip.MustParsePrefix("255.255.255.255/32"), // limited broadcast
	netip.MustParsePrefix("64:ff9b:1::/48"),     // local-use NAT64 (RFC 8215)
}

var (
	// nat64 is the well-known NAT64 prefix (RFC 6052); the IPv4 address
	// is in the last 32 bits.
	nat64 = netip.MustParsePrefix("64:ff9b::/96")
	// sixToFour is 6to4 (RFC 3056); the IPv4 address follows the prefix.
	sixToFour = netip.MustParsePrefix("2002::/16")
)

// isPublic reports whether ip is a unicast address routable on the public
// internet, as far as a name server is concerned.
func isPublic(ip netip.Addr) bool {
	ip = ip.Unmap()
	if !ip.IsValid() ||
		ip.IsUnspecified() ||
		ip.IsLoopback() ||
		ip.IsPrivate() || // RFC 1918 and fc00::/7
		ip.IsLinkLocalUnicast() ||
		ip.IsLinkLocalMulticast() ||
		ip.IsInterfaceLocalMulticast() ||
		ip.IsMulticast() {
		return false
	}
	for _, p := range nonPublic {
		if p.Contains(ip) {
			return false
		}
	}
	// IPv6 addresses that translate to an IPv4 address are only as public
	// as the address they embed.
	if b := ip.As16(); nat64.Contains(ip) {
		return isPublic(netip.AddrFrom4([4]byte(b[12:16])))
	} else if sixToFour.Contains(ip) {
		return isPublic(netip.AddrFrom4([4]byte(b[2:6])))
	}
	return true
}

// publicAddr checks that the server at hostPort (as returned by
// normalizeServer) is a public IP address on the DNS port, and returns the
// "ip:port" to dial.
//
// Hostnames are refused outright rather than resolved: resolving them would
// go through the resolver of the network the service runs in, and both the
// answer and whether there was one tell a caller about that network.
func publicAddr(address, hostPort string) (string, error) {
	address = strings.TrimSpace(address)
	host, port, err := net.SplitHostPort(hostPort)
	if err != nil {
		return "", fmt.Errorf("invalid server address %q", address)
	}

	ip, err := netip.ParseAddr(host)
	if err != nil || ip.Zone() != "" {
		return "", fmt.Errorf("server %q must be an IP address", address)
	}
	if !isPublic(ip) {
		return "", fmt.Errorf("server address %q is not a public address", address)
	}
	if port != "53" {
		return "", fmt.Errorf("server %q: only port 53 is allowed", address)
	}
	return hostPort, nil
}
