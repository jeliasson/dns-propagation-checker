package resolve

import (
	"context"
	"errors"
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

		"127.0.0.1":        false,
		"127.8.8.8":        false,
		"::1":              false,
		"10.0.0.1":         false,
		"172.16.0.1":       false,
		"172.31.255.255":   false,
		"192.168.1.1":      false,
		"169.254.169.254":  false,
		"fe80::1":          false,
		"100.64.0.1":       false,
		"100.127.255.255":  false,
		"fc00::1":          false,
		"fd12:3456::1":     false,
		"0.0.0.0":          false,
		"0.1.2.3":          false,
		"::":               false,
		"224.0.0.251":      false,
		"239.255.255.250":  false,
		"ff02::fb":         false,
		"ff0e::1":          false,
		"255.255.255.255":  false,
		"::ffff:127.0.0.1": false,
		"::ffff:10.0.0.1":  false,
	}
	for in, want := range tests {
		if got := isPublic(netip.MustParseAddr(in)); got != want {
			t.Errorf("isPublic(%s) = %v, want %v", in, got, want)
		}
	}
}

// fakeLookup makes hostnames resolve from a fixed table for the duration of a
// test.
func fakeLookup(t *testing.T, table map[string][]string) {
	t.Helper()
	orig := lookupHost
	t.Cleanup(func() { lookupHost = orig })
	lookupHost = func(_ context.Context, host string) ([]netip.Addr, error) {
		addrs, ok := table[host]
		if !ok {
			return nil, errors.New("no such host")
		}
		var out []netip.Addr
		for _, a := range addrs {
			out = append(out, netip.MustParseAddr(a))
		}
		return out, nil
	}
}

func TestPublicOnlyRejectsNonPublicServers(t *testing.T) {
	fakeLookup(t, map[string][]string{
		"evil.example":  {"127.0.0.1"},
		"mixed.example": {"9.9.9.9", "10.1.2.3"},
		"v6.example":    {"fd00::53"},
	})

	for _, addr := range []string{
		"127.0.0.1", "127.0.0.1:5353", "10.0.0.53", "192.168.0.1:53",
		"169.254.169.254", "100.64.0.1", "[::1]:53", "::1", "fd00::1",
		"fe80::1", "0.0.0.0", "224.0.0.1", "255.255.255.255",
		"evil.example", "evil.example:53", "mixed.example", "v6.example",
		"nonexistent.example",
	} {
		_, err := Do(context.Background(), Request{
			Servers:    []Server{{Address: addr}},
			Records:    []Record{{FQDN: "example.com", Type: "A"}},
			PublicOnly: true,
		})
		if err == nil {
			t.Errorf("server %q should have been rejected", addr)
		}
	}
}

func TestPublicOnlyAcceptsPublicServers(t *testing.T) {
	fakeLookup(t, map[string][]string{
		"ns.example": {"192.0.2.53", "2001:db8::53"},
	})

	for _, tc := range []struct{ in, want string }{
		{"8.8.8.8", "8.8.8.8:53"},
		{"1.1.1.1:5353", "1.1.1.1:5353"},
		{"2606:4700:4700::1111", "[2606:4700:4700::1111]:53"},
		// A hostname is dialled at the address that was checked.
		{"ns.example", "192.0.2.53:53"},
		{"ns.example:5353", "192.0.2.53:5353"},
	} {
		targets, _, err := normalizeRequest(context.Background(), Request{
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

func TestPublicOnlyRejectsLocalhostByRealLookup(t *testing.T) {
	// No fake: "localhost" resolves to loopback through the system resolver
	// (or fails to resolve), and either way must be refused.
	_, err := Do(context.Background(), Request{
		Servers:    []Server{{Address: "localhost"}},
		Records:    []Record{{FQDN: "example.com", Type: "A"}},
		PublicOnly: true,
	})
	if err == nil {
		t.Fatal("localhost should have been rejected")
	}
}

func TestPublicOnlyErrorNamesTheServer(t *testing.T) {
	_, err := Do(context.Background(), Request{
		Servers:    []Server{{Address: "10.0.0.1"}},
		Records:    []Record{{FQDN: "example.com", Type: "A"}},
		PublicOnly: true,
	})
	if err == nil || !strings.Contains(err.Error(), "10.0.0.1") || !strings.Contains(err.Error(), "public") {
		t.Errorf("error = %v, want one naming the server and why", err)
	}
}

func TestWithoutPublicOnlyLoopbackIsAllowed(t *testing.T) {
	// The CLI does not set PublicOnly: checking a local resolver is legitimate.
	if _, _, err := normalizeRequest(context.Background(), Request{
		Servers: []Server{{Address: "127.0.0.1:5353"}},
		Records: []Record{{FQDN: "example.com", Type: "A"}},
	}); err != nil {
		t.Errorf("unexpected error %v", err)
	}
}
