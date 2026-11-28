package resolve

import (
	"context"
	"net/netip"
	"strings"
	"testing"
)

func TestIsPublic(t *testing.T) {
	tests := map[string]bool{
		"1.1.1.1":              true,
		"8.8.8.8":              true,
		"2606:4700:4700::1111": true,
		"100.63.255.255":       true,
		"100.128.0.0":          true,
		"172.32.0.1":           true,
		"192.0.1.1":            true,
		"198.17.255.255":       true,
		"198.20.0.0":           true,
		"239.255.255.255":      false,
		"64:ff9b::808:808":     true, // NAT64 of 8.8.8.8
		"2002:808:808::1":      true, // 6to4 of 8.8.8.8

		"127.0.0.1":          false,
		"127.0.0.11":         false,
		"127.8.8.8":          false,
		"::1":                false,
		"10.0.0.1":           false,
		"172.16.0.1":         false,
		"172.31.255.255":     false,
		"192.168.1.1":        false,
		"169.254.169.254":    false,
		"fe80::1":            false,
		"100.64.0.1":         false,
		"100.127.255.255":    false,
		"fc00::1":            false,
		"fd12:3456::1":       false,
		"0.0.0.0":            false,
		"0.1.2.3":            false,
		"::":                 false,
		"224.0.0.251":        false,
		"ff02::fb":           false,
		"ff0e::1":            false,
		"255.255.255.255":    false,
		"::ffff:127.0.0.1":   false,
		"::ffff:127.0.0.11":  false,
		"::ffff:10.0.0.1":    false,
		"192.0.0.1":          false,
		"192.0.0.255":        false,
		"198.18.0.1":         false,
		"198.19.255.255":     false,
		"240.0.0.1":          false,
		"254.255.255.255":    false,
		"64:ff9b::a00:1":     false, // NAT64 of 10.0.0.1
		"64:ff9b::7f00:b":    false, // NAT64 of 127.0.0.11
		"64:ff9b:1::808:808": false, // local-use NAT64
		"2002:a00:1::1":      false, // 6to4 of 10.0.0.1
		"2002:7f00:1::":      false, // 6to4 of 127.0.0.1
		"2002:c612:1::":      false, // 6to4 of 198.18.0.1
	}
	for in, want := range tests {
		if got := isPublic(netip.MustParseAddr(in)); got != want {
			t.Errorf("isPublic(%s) = %v, want %v", in, got, want)
		}
	}
}

func publicOnly(addr string) error {
	_, err := Do(context.Background(), Request{
		Servers:    []Server{{Address: addr}},
		Records:    []Record{{FQDN: "example.com", Type: "A"}},
		PublicOnly: true,
	})
	return err
}

func TestPublicOnlyRejectsNonPublicServers(t *testing.T) {
	for _, addr := range []string{
		"127.0.0.1", "127.0.0.11", "::ffff:127.0.0.11", "[::ffff:127.0.0.11]:53",
		"10.0.0.53", "10.0.0.1", "192.168.0.1:53", "169.254.169.254", "100.64.0.1",
		"198.18.0.1", "240.0.0.1", "192.0.0.1", "[::1]:53", "::1", "fd00::1",
		"fe80::1", "0.0.0.0", "224.0.0.1", "255.255.255.255",
		"64:ff9b::a00:1", "2002:a00:1::1",
	} {
		err := publicOnly(addr)
		if err == nil || !strings.Contains(err.Error(), "not a public address") {
			t.Errorf("server %q: error = %v, want a non-public rejection", addr, err)
		}
	}
}

func TestPublicOnlyRejectsHostnamesWithoutLookingThemUp(t *testing.T) {
	// No resolver is consulted, so a name that exists on the host's network
	// and one that does not get the very same answer.
	for _, addr := range []string{
		"localhost", "coolify-db", "coolify-db:53", "nonexistent.invalid",
		"dns.google", "one.one.one.one:53",
	} {
		err := publicOnly(addr)
		want := `server "` + addr + `" must be an IP address`
		if err == nil || err.Error() != want {
			t.Errorf("server %q: error = %v, want %q", addr, err, want)
		}
	}
}

func TestPublicOnlyRejectsZonedAddresses(t *testing.T) {
	if err := publicOnly("2606:4700:4700::1111%eth0"); err == nil {
		t.Error("a zoned address should be rejected")
	}
}

func TestPublicOnlyAllowsOnlyPort53(t *testing.T) {
	for _, addr := range []string{"1.1.1.1:5353", "8.8.8.8:1", "1.1.1.1:65535", "[2606:4700:4700::1111]:853"} {
		err := publicOnly(addr)
		if err == nil || !strings.Contains(err.Error(), "only port 53") {
			t.Errorf("server %q: error = %v, want a port rejection", addr, err)
		}
	}
}

func TestPublicOnlyAcceptsPublicServers(t *testing.T) {
	for _, tc := range []struct{ in, want string }{
		{"8.8.8.8", "8.8.8.8:53"},
		{"1.1.1.1", "1.1.1.1:53"},
		{"1.1.1.1:53", "1.1.1.1:53"},
		{"2606:4700:4700::1111", "[2606:4700:4700::1111]:53"},
		{"[2001:4860:4860::8888]:53", "[2001:4860:4860::8888]:53"},
	} {
		targets, _, err := normalizeRequest(Request{
			Servers:    []Server{{Address: tc.in}},
			Records:    []Record{{FQDN: "example.com", Type: "A"}},
			PublicOnly: true,
		})
		if err != nil {
			t.Errorf("%q: unexpected error %v", tc.in, err)
			continue
		}
		if targets[0].Addr != tc.want {
			t.Errorf("%q: dial address = %q, want %q", tc.in, targets[0].Addr, tc.want)
		}
		if targets[0].Server.Address != tc.in {
			t.Errorf("%q: displayed address changed to %q", tc.in, targets[0].Server.Address)
		}
	}
}

func TestPublicOnlyErrorNamesTheServer(t *testing.T) {
	err := publicOnly("10.0.0.1")
	if err == nil || !strings.Contains(err.Error(), "10.0.0.1") || !strings.Contains(err.Error(), "public") {
		t.Errorf("error = %v, want one naming the server and why", err)
	}
}

func TestWithoutPublicOnlyHostnamesLoopbackAndPortsAreAllowed(t *testing.T) {
	// The CLI does not set PublicOnly: checking a local resolver, or one by
	// name or on another port, is legitimate from your own machine.
	for _, addr := range []string{"127.0.0.1:5353", "localhost", "ns.example:5353"} {
		if _, _, err := normalizeRequest(Request{
			Servers: []Server{{Address: addr}},
			Records: []Record{{FQDN: "example.com", Type: "A"}},
		}); err != nil {
			t.Errorf("%q: unexpected error %v", addr, err)
		}
	}
}
