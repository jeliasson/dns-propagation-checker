package resolve

import (
	"context"
	"fmt"
	"net"
	"net/netip"
	"strings"
)

// lookupHost resolves a server hostname. It is a variable so tests can
// answer without a real resolver.
var lookupHost = func(ctx context.Context, host string) ([]netip.Addr, error) {
	return net.DefaultResolver.LookupNetIP(ctx, "ip", host)
}

// nonPublic lists ranges that netip's predicates do not already cover.
var nonPublic = []netip.Prefix{
	netip.MustParsePrefix("0.0.0.0/8"),          // "this network"
	netip.MustParsePrefix("100.64.0.0/10"),      // CGNAT shared address space
	netip.MustParsePrefix("255.255.255.255/32"), // limited broadcast
}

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
	return true
}

// publicAddr checks that the server at hostPort (as returned by
// normalizeServer) only points at public addresses, and returns the
// "ip:port" to dial. A hostname is resolved here so that the address that
// was checked is the address that gets queried; every address it resolves
// to must be public, so a name cannot smuggle in a private one.
func publicAddr(ctx context.Context, address, hostPort string) (string, error) {
	host, port, err := net.SplitHostPort(hostPort)
	if err != nil {
		return "", fmt.Errorf("invalid server address %q", address)
	}
	address = strings.TrimSpace(address)

	if ip, err := netip.ParseAddr(host); err == nil {
		if !isPublic(ip) {
			return "", fmt.Errorf("server address %q is not a public address", address)
		}
		return hostPort, nil
	}

	ips, err := lookupHost(ctx, host)
	if err != nil || len(ips) == 0 {
		return "", fmt.Errorf("could not resolve server %q", address)
	}
	for _, ip := range ips {
		if !isPublic(ip) {
			return "", fmt.Errorf("server %q resolves to %s, which is not a public address", address, ip.Unmap())
		}
	}
	return net.JoinHostPort(ips[0].Unmap().String(), port), nil
}
