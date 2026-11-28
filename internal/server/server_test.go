package server

import (
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jeliasson/dns-propagation-checker/internal/resolve"
)

func newTestServer(t *testing.T) *Server {
	t.Helper()
	cfg := DefaultConfig()
	cfg.QueryTimeout = 500 * time.Millisecond
	cfg.Logger = slog.New(slog.NewTextHandler(io.Discard, nil))
	s := New(cfg)
	t.Cleanup(s.Close)
	return s
}

func do(t *testing.T, s *Server, method, path, body string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	rec := httptest.NewRecorder()
	s.ServeHTTP(rec, req)
	return rec
}

func TestIndexIsServedFromTheBinary(t *testing.T) {
	s := newTestServer(t)

	rec := do(t, s, http.MethodGet, "/", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("GET / = %d", rec.Code)
	}
	if !strings.Contains(rec.Body.String(), "DNS Propagation Checker") {
		t.Error("index.html did not come back")
	}

	for _, asset := range []string{"/app.js", "/style.css", "/favicon.svg"} {
		if rec := do(t, s, http.MethodGet, asset, ""); rec.Code != http.StatusOK {
			t.Errorf("GET %s = %d", asset, rec.Code)
		}
	}
	if rec := do(t, s, http.MethodGet, "/nope.txt", ""); rec.Code != http.StatusNotFound {
		t.Errorf("GET /nope.txt = %d, want 404", rec.Code)
	}
}

func TestHealthz(t *testing.T) {
	if rec := do(t, newTestServer(t), http.MethodGet, "/healthz", ""); rec.Code != http.StatusOK {
		t.Fatalf("GET /healthz = %d", rec.Code)
	}
}

func TestDefaultsEndpoint(t *testing.T) {
	rec := do(t, newTestServer(t), http.MethodGet, "/api/defaults", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/defaults = %d", rec.Code)
	}

	var body struct {
		Servers     []map[string]string `json:"servers"`
		RecordTypes []string            `json:"record_types"`
		Records     []map[string]string `json:"records"`
		Limits      map[string]int      `json:"limits"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if len(body.Servers) == 0 || len(body.RecordTypes) == 0 || len(body.Records) == 0 {
		t.Errorf("defaults are incomplete: %+v", body)
	}
	if body.Limits["max_servers"] == 0 || body.Limits["max_records"] == 0 {
		t.Errorf("limits missing: %+v", body.Limits)
	}
}

func TestQueryRejectsBadRequests(t *testing.T) {
	s := newTestServer(t)

	tests := []struct {
		name string
		body string
		want int
	}{
		{name: "not json", body: "{", want: http.StatusBadRequest},
		{name: "unknown field", body: `{"nope":1}`, want: http.StatusBadRequest},
		{name: "no records", body: `{"servers":[{"address":"1.1.1.1"}]}`, want: http.StatusBadRequest},
		{
			name: "injection attempt in name",
			body: `{"records":[{"fqdn":"a;rm -rf /","type":"A"}]}`,
			want: http.StatusBadRequest,
		},
		{
			name: "injection attempt in server",
			body: `{"records":[{"fqdn":"example.com","type":"A"}],"servers":[{"address":"$(id)"}]}`,
			want: http.StatusBadRequest,
		},
		{
			name: "unsupported type",
			body: `{"records":[{"fqdn":"example.com","type":"ANY"}]}`,
			want: http.StatusBadRequest,
		},
	}

	for _, tc := range tests {
		rec := do(t, s, http.MethodPost, "/api/query", tc.body)
		if rec.Code != tc.want {
			t.Errorf("%s: status = %d, want %d (%s)", tc.name, rec.Code, tc.want, rec.Body.String())
		}
		var body map[string]string
		if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil || body["error"] == "" {
			t.Errorf("%s: expected a JSON error body, got %q", tc.name, rec.Body.String())
		}
	}
}

func TestQueryRejectsOversizedBody(t *testing.T) {
	s := newTestServer(t)
	rec := do(t, s, http.MethodPost, "/api/query", `{"records":[`+strings.Repeat("x", 100<<10)+`]}`)
	if rec.Code != http.StatusRequestEntityTooLarge && rec.Code != http.StatusBadRequest {
		t.Errorf("status = %d, want 413 or 400", rec.Code)
	}
}

func TestQueryRejectsWrongMethod(t *testing.T) {
	// GET /api/query falls through to the static handler, which has no such
	// file; what matters is that it is not treated as a query.
	rec := do(t, newTestServer(t), http.MethodGet, "/api/query", "")
	if rec.Code == http.StatusOK {
		t.Error("GET /api/query should not succeed")
	}
}

// newPrivateTestServer is newTestServer with the public-address restriction
// lifted, so tests can query servers on loopback.
func newPrivateTestServer(t *testing.T, tweak func(*Config)) *Server {
	t.Helper()
	cfg := DefaultConfig()
	cfg.QueryTimeout = 500 * time.Millisecond
	cfg.Logger = slog.New(slog.NewTextHandler(io.Discard, nil))
	cfg.allowPrivateServers = true
	if tweak != nil {
		tweak(&cfg)
	}
	s := New(cfg)
	t.Cleanup(s.Close)
	return s
}

func TestQueryReturnsResultsForUnreachableServer(t *testing.T) {
	s := newPrivateTestServer(t, nil)

	// Port 1 on loopback will not answer; the request should still succeed
	// with the failure recorded per answer.
	rec := do(t, s, http.MethodPost, "/api/query",
		`{"servers":[{"name":"dead","address":"127.0.0.1:1"}],"records":[{"fqdn":"example.com","type":"A"}]}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d (%s)", rec.Code, rec.Body.String())
	}

	var result struct {
		Diff    bool `json:"diff"`
		Records []struct {
			Diff    bool `json:"diff"`
			Answers []struct {
				Error string `json:"error"`
			} `json:"answers"`
		} `json:"records"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &result); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if len(result.Records) != 1 || len(result.Records[0].Answers) != 1 {
		t.Fatalf("unexpected shape: %+v", result)
	}
	if result.Records[0].Answers[0].Error == "" {
		t.Error("expected the unreachable server's failure to be reported")
	}
}

func TestRateLimitReturns429(t *testing.T) {
	cfg := DefaultConfig()
	cfg.RateBurst = 2
	cfg.RateWindow = time.Minute
	cfg.Logger = slog.New(slog.NewTextHandler(io.Discard, nil))
	s := New(cfg)
	defer s.Close()

	// Invalid bodies still consume budget, which keeps the limiter cheap and
	// means a hostile caller cannot get free attempts.
	body := `{"records":[{"fqdn":"example.com","type":"NOPE"}]}`
	for i := range 2 {
		if rec := do(t, s, http.MethodPost, "/api/query", body); rec.Code == http.StatusTooManyRequests {
			t.Fatalf("request %d was limited too early", i+1)
		}
	}

	rec := do(t, s, http.MethodPost, "/api/query", body)
	if rec.Code != http.StatusTooManyRequests {
		t.Fatalf("status = %d, want 429", rec.Code)
	}
	if rec.Header().Get("Retry-After") == "" {
		t.Error("429 should carry Retry-After")
	}
}

func keyServer(t *testing.T, tweak func(*Config)) *Server {
	t.Helper()
	cfg := DefaultConfig()
	if tweak != nil {
		tweak(&cfg)
	}
	s := New(cfg)
	t.Cleanup(s.Close)
	return s
}

func keyRequest(remote string, headers ...string) *http.Request {
	req := httptest.NewRequest(http.MethodPost, "/api/query", nil)
	req.RemoteAddr = remote
	for i := 0; i+1 < len(headers); i += 2 {
		req.Header.Add(headers[i], headers[i+1])
	}
	return req
}

func TestClientKeyIgnoresHeadersByDefault(t *testing.T) {
	s := keyServer(t, nil)
	req := keyRequest("203.0.113.9:4321",
		"X-Forwarded-For", "198.51.100.1, 10.0.0.1",
		"CF-Connecting-IP", "198.51.100.2")
	if got := s.clientKey(req); got != "203.0.113.9" {
		t.Errorf("clientKey = %q, want the socket address", got)
	}
}

func TestClientKeyFromClientIPHeader(t *testing.T) {
	s := keyServer(t, func(c *Config) { c.ClientIPHeader = "CF-Connecting-IP" })

	tests := []struct {
		name    string
		headers []string
		want    string
	}{
		{"header wins over a forged forwarded-for", []string{
			"CF-Connecting-IP", "198.51.100.7", "X-Forwarded-For", "192.0.2.66"}, "198.51.100.7"},
		{"header name is case-insensitive", []string{"cf-connecting-ip", " 198.51.100.7 "}, "198.51.100.7"},
		{"mapped v4 is keyed as v4", []string{"CF-Connecting-IP", "::ffff:198.51.100.7"}, "198.51.100.7"},
		{"missing header falls back to the socket", nil, "203.0.113.9"},
		{"garbage falls back to the socket", []string{"CF-Connecting-IP", "not-an-ip"}, "203.0.113.9"},
		{"a list is not an address", []string{"CF-Connecting-IP", "198.51.100.7, 192.0.2.1"}, "203.0.113.9"},
	}
	for _, tc := range tests {
		if got := s.clientKey(keyRequest("203.0.113.9:4321", tc.headers...)); got != tc.want {
			t.Errorf("%s: clientKey = %q, want %q", tc.name, got, tc.want)
		}
	}
}

func TestClientKeyFromTrustedHops(t *testing.T) {
	tests := []struct {
		name string
		hops int
		xff  []string
		want string
	}{
		{"one hop takes the right-most entry", 1, []string{"198.51.100.1"}, "198.51.100.1"},
		{"one hop ignores what the client prepended", 1, []string{"192.0.2.66, 198.51.100.1"}, "198.51.100.1"},
		{"two hops skip the inner proxy", 2, []string{"198.51.100.1, 10.0.1.15"}, "198.51.100.1"},
		{"two hops ignore a forged prefix", 2, []string{"192.0.2.66, 192.0.2.67, 198.51.100.1, fddf::1"}, "198.51.100.1"},
		{"entries across header lines keep their order", 2, []string{"192.0.2.66", "198.51.100.1, fddf::1"}, "198.51.100.1"},
		{"entries with ports are understood", 1, []string{"198.51.100.1:5555"}, "198.51.100.1"},
		{"too few entries fall back to the socket", 2, []string{"198.51.100.1"}, "203.0.113.9"},
		{"no header falls back to the socket", 1, nil, "203.0.113.9"},
		{"a garbage entry falls back to the socket", 1, []string{"198.51.100.1, nonsense"}, "203.0.113.9"},
	}
	for _, tc := range tests {
		s := keyServer(t, func(c *Config) { c.TrustedHops = tc.hops })
		var headers []string
		for _, v := range tc.xff {
			headers = append(headers, "X-Forwarded-For", v)
		}
		if got := s.clientKey(keyRequest("203.0.113.9:4321", headers...)); got != tc.want {
			t.Errorf("%s: clientKey = %q, want %q", tc.name, got, tc.want)
		}
	}
}

func TestClientKeyHeaderTakesPrecedenceOverHops(t *testing.T) {
	s := keyServer(t, func(c *Config) {
		c.ClientIPHeader = "CF-Connecting-IP"
		c.TrustedHops = 1
	})
	req := keyRequest("203.0.113.9:4321", "CF-Connecting-IP", "198.51.100.7", "X-Forwarded-For", "198.51.100.1")
	if got := s.clientKey(req); got != "198.51.100.7" {
		t.Errorf("clientKey = %q, want the header", got)
	}
	// Without the header, the hop count still applies.
	req = keyRequest("203.0.113.9:4321", "X-Forwarded-For", "198.51.100.1")
	if got := s.clientKey(req); got != "198.51.100.1" {
		t.Errorf("clientKey = %q, want the forwarded entry", got)
	}
}

func TestClientKeyGroupsIPv6ByPrefix(t *testing.T) {
	s := keyServer(t, func(c *Config) { c.ClientIPHeader = "CF-Connecting-IP" })
	key := func(remote string, headers ...string) string {
		return s.clientKey(keyRequest(remote, headers...))
	}

	a := key("[2001:db8:1:2::1]:443")
	if a != "2001:db8:1:2::/64" {
		t.Errorf("socket key = %q, want the /64", a)
	}
	if b := key("[2001:db8:1:2:ffff:ffff:ffff:ffff]:443"); b != a {
		t.Errorf("same /64 got different keys %q and %q", a, b)
	}
	if c := key("[2001:db8:1:3::1]:443"); c == a {
		t.Errorf("different /64s share key %q", c)
	}
	if h := key("192.0.2.1:1", "CF-Connecting-IP", "2001:db8:1:2:abcd::9"); h != a {
		t.Errorf("header key = %q, want %q", h, a)
	}
	if z := key("[fe80::1%eth0]:443"); z != "fe80::/64" {
		t.Errorf("zoned key = %q", z)
	}
}

// budgetRequest is a one-server, one-record query against addr from a client
// at remote, with any extra headers.
func budgetRequest(s *Server, addr, remote string, headers ...string) *httptest.ResponseRecorder {
	body := `{"servers":[{"address":"` + addr + `"}],"records":[{"fqdn":"a.example","type":"NOPE"}]}`
	req := httptest.NewRequest(http.MethodPost, "/api/query", strings.NewReader(body))
	req.RemoteAddr = remote
	for i := 0; i+1 < len(headers); i += 2 {
		req.Header.Add(headers[i], headers[i+1])
	}
	rec := httptest.NewRecorder()
	s.ServeHTTP(rec, req)
	return rec
}

func TestQueryBudgetIsNotResetByForgedForwardedFor(t *testing.T) {
	for _, tc := range []struct {
		name  string
		tweak func(*Config)
		real  func(client string) []string
	}{
		{
			name:  "behind Cloudflare with CF-Connecting-IP",
			tweak: func(c *Config) { c.ClientIPHeader = "CF-Connecting-IP" },
			real: func(client string) []string {
				return []string{"CF-Connecting-IP", client}
			},
		},
		{
			name:  "behind Cloudflare and Traefik with two hops",
			tweak: func(c *Config) { c.TrustedHops = 2 },
			real: func(client string) []string {
				return []string{"X-Forwarded-For", client + ", fddf::1"}
			},
		},
	} {
		s := newPrivateTestServer(t, func(c *Config) {
			c.QueryBudget = 2
			c.RateBurst = 100
			tc.tweak(c)
		})
		const proxy = "10.0.1.15:40000"
		forged := func(i int, client string) []string {
			h := tc.real(client)
			if h[0] == "X-Forwarded-For" {
				h[1] = fmt.Sprintf("192.0.2.%d, ", i) + h[1]
			} else {
				h = append(h, "X-Forwarded-For", fmt.Sprintf("192.0.2.%d", i))
			}
			return h
		}

		for i := range 2 {
			if rec := budgetRequest(s, "192.0.2.1", proxy, forged(i, "198.51.100.1")...); rec.Code != http.StatusBadRequest {
				t.Fatalf("%s: request %d: status = %d, want 400 (%s)", tc.name, i, rec.Code, rec.Body.String())
			}
		}
		if rec := budgetRequest(s, "192.0.2.1", proxy, forged(99, "198.51.100.1")...); rec.Code != http.StatusTooManyRequests {
			t.Errorf("%s: forged header got a fresh budget, status = %d", tc.name, rec.Code)
		}
		// Another real client behind the same proxy has a budget of its own.
		if rec := budgetRequest(s, "192.0.2.1", proxy, forged(1, "198.51.100.2")...); rec.Code != http.StatusBadRequest {
			t.Errorf("%s: second client shares the first one's budget, status = %d", tc.name, rec.Code)
		}
	}
}

func TestQueryBudgetIsSharedAcrossAnIPv6Prefix(t *testing.T) {
	s := newPrivateTestServer(t, func(c *Config) {
		c.QueryBudget = 1
		c.RateBurst = 100
	})
	if rec := budgetRequest(s, "192.0.2.1", "[2001:db8:1:2::1]:443"); rec.Code != http.StatusBadRequest {
		t.Fatalf("first request: status = %d", rec.Code)
	}
	if rec := budgetRequest(s, "192.0.2.1", "[2001:db8:1:2::abcd]:443"); rec.Code != http.StatusTooManyRequests {
		t.Errorf("another address in the same /64 got a fresh budget, status = %d", rec.Code)
	}
	if rec := budgetRequest(s, "192.0.2.1", "[2001:db8:1:3::1]:443"); rec.Code != http.StatusBadRequest {
		t.Errorf("a different /64 should have its own budget, status = %d", rec.Code)
	}
}

func TestRateLimitIsSharedAcrossAnIPv6Prefix(t *testing.T) {
	s := newPrivateTestServer(t, func(c *Config) { c.RateBurst = 1 })
	if rec := budgetRequest(s, "192.0.2.1", "[2001:db8:1:2::1]:443"); rec.Code == http.StatusTooManyRequests {
		t.Fatal("first request was limited")
	}
	if rec := budgetRequest(s, "192.0.2.1", "[2001:db8:1:2::2]:443"); rec.Code != http.StatusTooManyRequests {
		t.Errorf("another address in the same /64 got a fresh request limit, status = %d", rec.Code)
	}
}

// countingServer listens on UDP loopback, never answers, and counts the
// packets it receives.
func countingServer(t *testing.T) (string, *atomic.Int64) {
	t.Helper()
	conn, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	t.Cleanup(func() { conn.Close() })
	var n atomic.Int64
	go func() {
		buf := make([]byte, 4096)
		for {
			if _, _, err := conn.ReadFrom(buf); err != nil {
				return
			}
			n.Add(1)
		}
	}()
	return conn.LocalAddr().String(), &n
}

func TestOverBudgetRequestSendsNoQueries(t *testing.T) {
	s := newPrivateTestServer(t, func(c *Config) {
		c.QueryBudget = 3
		c.RateBurst = 100
		c.QueryTimeout = 50 * time.Millisecond
	})
	addr, received := countingServer(t)

	// Two servers x two records = 4 queries, one more than the budget.
	body := `{"servers":[{"address":"` + addr + `"},{"address":"` + addr + `"}],` +
		`"records":[{"fqdn":"a.example","type":"A"},{"fqdn":"b.example","type":"A"}]}`
	rec := do(t, s, http.MethodPost, "/api/query", body)
	if rec.Code != http.StatusTooManyRequests {
		t.Fatalf("status = %d, want 429 (%s)", rec.Code, rec.Body.String())
	}
	if rec.Header().Get("Retry-After") == "" {
		t.Error("429 should carry Retry-After")
	}

	// A request that fits proves the listener counts what it gets.
	one := `{"servers":[{"address":"` + addr + `"}],"records":[{"fqdn":"a.example","type":"A"}]}`
	if rec := do(t, s, http.MethodPost, "/api/query", one); rec.Code != http.StatusOK {
		t.Fatalf("in-budget request: status = %d (%s)", rec.Code, rec.Body.String())
	}
	deadline := time.Now().Add(2 * time.Second)
	for received.Load() == 0 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if got := received.Load(); got < 1 || got > 2 {
		// One query, possibly retried once by the client; never the four.
		t.Errorf("listener received %d packets, want only the in-budget query", got)
	}
}

func TestClientKeyHandlesMalformedRemoteAddr(t *testing.T) {
	s := newTestServer(t)
	req := httptest.NewRequest(http.MethodPost, "/api/query", nil)
	req.RemoteAddr = "weird"
	if got := s.clientKey(req); got != "weird" {
		t.Errorf("clientKey = %q", got)
	}
}

func TestCloseIsIdempotent(t *testing.T) {
	s := New(DefaultConfig())
	s.Close()
	s.Close() // must not panic on a double close
}

func queryBody(addr string) string {
	return `{"servers":[{"name":"x","address":"` + addr + `"}],"records":[{"fqdn":"example.com","type":"A"}]}`
}

func errorOf(t *testing.T, rec *httptest.ResponseRecorder) string {
	t.Helper()
	var body map[string]string
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode %q: %v", rec.Body.String(), err)
	}
	return body["error"]
}

func TestQueryRejectsNonPublicServers(t *testing.T) {
	s := newTestServer(t)

	for _, addr := range []string{
		"127.0.0.1:1", "127.0.0.11", "::ffff:127.0.0.11", "10.0.0.1", "192.168.1.1",
		"172.16.0.53", "169.254.169.254", "100.64.0.1", "198.18.0.1", "240.0.0.1",
		"192.0.0.8", "[::1]:53", "fd00::53", "fe80::1", "0.0.0.0", "224.0.0.251",
		"255.255.255.255", "64:ff9b::a00:1", "2002:a00:1::1",
	} {
		rec := do(t, s, http.MethodPost, "/api/query", queryBody(addr))
		if rec.Code != http.StatusBadRequest {
			t.Errorf("%s: status = %d, want 400 (%s)", addr, rec.Code, rec.Body.String())
		}
	}
}

func TestQueryRejectsHostnamesWithoutRevealingAnything(t *testing.T) {
	s := newTestServer(t)

	// localhost resolves to loopback and coolify-db stands in for a name on
	// the host's network; nonexistent.invalid resolves nowhere. All three
	// must get the same answer, with no address in it.
	for _, addr := range []string{"localhost", "coolify-db", "nonexistent.invalid"} {
		rec := do(t, s, http.MethodPost, "/api/query", queryBody(addr))
		if rec.Code != http.StatusBadRequest {
			t.Errorf("%s: status = %d, want 400", addr, rec.Code)
			continue
		}
		if got, want := errorOf(t, rec), `server "`+addr+`" must be an IP address`; got != want {
			t.Errorf("%s: error = %q, want %q", addr, got, want)
		}
	}
}

func TestQueryRejectsPortsOtherThan53(t *testing.T) {
	s := newTestServer(t)
	for _, addr := range []string{"1.1.1.1:5353", "8.8.8.8:1", "[2606:4700:4700::1111]:853"} {
		rec := do(t, s, http.MethodPost, "/api/query", queryBody(addr))
		if rec.Code != http.StatusBadRequest || !strings.Contains(errorOf(t, rec), "only port 53") {
			t.Errorf("%s: status = %d (%s), want 400 for the port", addr, rec.Code, rec.Body.String())
		}
	}
}

func TestQueryAcceptsPublicServers(t *testing.T) {
	s := newTestServer(t)
	// An unsupported record type fails validation after the servers have
	// passed, so this checks the server is accepted without sending queries.
	for _, addr := range []string{"1.1.1.1", "8.8.8.8", "1.1.1.1:53", "2606:4700:4700::1111"} {
		body := `{"servers":[{"address":"` + addr + `"}],"records":[{"fqdn":"example.com","type":"NOPE"}]}`
		rec := do(t, s, http.MethodPost, "/api/query", body)
		if got := errorOf(t, rec); !strings.Contains(got, "unsupported record type") {
			t.Errorf("%s: error = %q, want the server accepted", addr, got)
		}
	}
}

func TestQueryBudgetChargesPerDNSQuery(t *testing.T) {
	s := newPrivateTestServer(t, func(cfg *Config) {
		cfg.QueryBudget = 10
		cfg.RateBurst = 100
	})

	// Invalid types keep these off the network; the budget is charged before
	// validation, like the request limit. Three default servers x three
	// records costs 9 queries.
	nine := `{"records":[{"fqdn":"a.example","type":"NOPE"},{"fqdn":"b.example","type":"NOPE"},{"fqdn":"c.example","type":"NOPE"}]}`
	if rec := do(t, s, http.MethodPost, "/api/query", nine); rec.Code != http.StatusBadRequest {
		t.Fatalf("first request: status = %d, want 400 (%s)", rec.Code, rec.Body.String())
	}

	rec := do(t, s, http.MethodPost, "/api/query", nine)
	if rec.Code != http.StatusTooManyRequests {
		t.Fatalf("second request: status = %d, want 429", rec.Code)
	}
	if rec.Header().Get("Retry-After") == "" {
		t.Error("429 should carry Retry-After")
	}

	// The refused request consumed nothing, so one query's worth remains.
	one := `{"servers":[{"address":"192.0.2.1"}],"records":[{"fqdn":"a.example","type":"NOPE"}]}`
	if rec := do(t, s, http.MethodPost, "/api/query", one); rec.Code != http.StatusBadRequest {
		t.Fatalf("one-query request: status = %d, want 400 (%s)", rec.Code, rec.Body.String())
	}
	if rec := do(t, s, http.MethodPost, "/api/query", one); rec.Code != http.StatusTooManyRequests {
		t.Fatalf("budget should now be spent, status = %d", rec.Code)
	}
}

func TestQueryCost(t *testing.T) {
	records := func(n int) []resolve.Record { return make([]resolve.Record, n) }
	servers := func(n int) []resolve.Server { return make([]resolve.Server, n) }

	tests := []struct {
		name string
		req  queryRequest
		want int
	}{
		{"default servers", queryRequest{Records: records(2)}, 2 * len(resolve.DefaultServers)},
		{"maximum request", queryRequest{Servers: servers(16), Records: records(32)}, 512},
		{"no records", queryRequest{Servers: servers(4)}, 0},
		{"over the server cap is rejected, not charged", queryRequest{Servers: servers(17), Records: records(1)}, 0},
		{"over the record cap is rejected, not charged", queryRequest{Servers: servers(1), Records: records(33)}, 0},
	}
	for _, tc := range tests {
		if got := queryCost(tc.req); got != tc.want {
			t.Errorf("%s: cost = %d, want %d", tc.name, got, tc.want)
		}
	}
}

// silentServer listens on UDP loopback and never answers, like a name server
// that drops queries.
func silentServer(t *testing.T) string {
	t.Helper()
	conn, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	t.Cleanup(func() { conn.Close() })
	go func() {
		buf := make([]byte, 4096)
		for {
			if _, _, err := conn.ReadFrom(buf); err != nil {
				return
			}
		}
	}()
	return conn.LocalAddr().String()
}

func TestQueryAgainstSilentServerStopsAtDeadline(t *testing.T) {
	const (
		queryTimeout = 200 * time.Millisecond
		margin       = 300 * time.Millisecond
	)
	s := newPrivateTestServer(t, func(cfg *Config) {
		cfg.QueryTimeout = queryTimeout
		cfg.deadlineMargin = margin
	})
	addr := silentServer(t)

	// The worst case: 16 servers x 32 records, 512 queries. At 16 in flight
	// and 200ms each, running them all would take 6.4s; the request deadline
	// of 500ms must cut that short.
	var req queryRequest
	for i := range resolve.MaxServers {
		req.Servers = append(req.Servers, resolve.Server{Name: fmt.Sprintf("s%d", i), Address: addr})
	}
	for j := range resolve.MaxRecords {
		req.Records = append(req.Records, resolve.Record{FQDN: fmt.Sprintf("r%d.example.com", j), Type: "A"})
	}
	body, _ := json.Marshal(req)

	started := time.Now()
	rec := do(t, s, http.MethodPost, "/api/query", string(body))
	elapsed := time.Since(started)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d (%s)", rec.Code, rec.Body.String())
	}
	if limit := queryTimeout + margin + time.Second; elapsed > limit {
		t.Errorf("request took %v, want under %v", elapsed, limit)
	}

	var result resolve.Result
	if err := json.Unmarshal(rec.Body.Bytes(), &result); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if len(result.Records) != resolve.MaxRecords {
		t.Fatalf("got %d records, want %d", len(result.Records), resolve.MaxRecords)
	}
	abandoned := 0
	for _, r := range result.Records {
		if len(r.Answers) != resolve.MaxServers {
			t.Fatalf("got %d answers, want %d", len(r.Answers), resolve.MaxServers)
		}
		for _, a := range r.Answers {
			if a.Error == "" {
				t.Errorf("%s @%s: expected an error from a silent server", r.Record.FQDN, a.Server.Name)
			}
			if strings.Contains(a.Error, "deadline exceeded") {
				abandoned++
			}
		}
	}
	if abandoned == 0 {
		t.Error("expected unfinished queries to be reported as abandoned at the deadline")
	}
}
