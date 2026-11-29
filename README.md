# DNS Propagation Checker

Query DNS records against many name servers at once and see where they
disagree, before you cut a zone over to new nameservers.

One static Go binary. Mostly a CLI, with a web UI embedded in the same binary
for when a browser is handier. It also ships as a `scratch` Docker image of
about 7 MB (3 MB compressed), where the binary is the whole image.

```
$ dnspc check example.com:NS example.com:MX @8.8.8.8 @1.1.1.1
example.com NS  MATCH
  8.8.8.8       a.iana-servers.net.  NOERROR 24ms
                b.iana-servers.net.
  1.1.1.1       a.iana-servers.net.  NOERROR 19ms
                b.iana-servers.net.

example.com MX  DIFF
  8.8.8.8       0 .                  NOERROR 21ms
  1.1.1.1       10 mail.example.com. NOERROR 18ms

2 record(s) in 31ms
```

The same binary serves a web UI with `dnspc serve`:

![The web UI comparing github.com records across three resolvers](docs/screenshot.png)

## Install

### From source

```bash
git clone https://github.com/jeliasson/dns-propagation-checker.git
cd dns-propagation-checker
make build
./dist/dnspc check example.com:NS
```

Requires Go 1.25+.

### Docker

```bash
docker run --rm ghcr.io/jeliasson/dns-propagation-checker check example.com:NS
```

### Nix

Run it without installing anything:

```bash
nix run github:jeliasson/dns-propagation-checker -- check example.com:NS
```

Or keep it around:

```bash
nix profile install github:jeliasson/dns-propagation-checker
```

The flake also exposes `overlays.default` for `pkgs.dnspc`, and
`nixosModules.default` with `programs.dnspc.enable = true;` to put `dnspc` on
PATH system wide.

## CLI

```
dnspc check [flags] <name>[:TYPE]... [@server]...
dnspc serve [flags]
dnspc healthcheck [flags]
dnspc version
```

A positional argument starting with `@` is a name server; anything else is a
name to look up. A name may carry its type inline as `example.com:MX`, or you
can apply types to every bare name with `-t`.

```bash
# A record against the default resolvers (Cloudflare, Google, Quad9)
dnspc check example.com

# Several types at once
dnspc check example.com -t A,AAAA,MX

# Compare the registrar's nameservers against the public resolvers
dnspc check example.com:NS @8.8.8.8 @ns1.registrar.net @1.1.1.1

# Label a column so the output is readable
dnspc check example.com @old=198.51.100.1 @new=203.0.113.1

# Non-standard port
dnspc check example.com @127.0.0.1:5353

# Machine readable
dnspc check example.com:NS --json | jq '.records[].answers[].values'
```

### `check` flags

| Flag            | Default | Meaning                                              |
| --------------- | ------- | ---------------------------------------------------- |
| `-t`, `-type`   | `A`     | Types for bare names, comma separated or repeated    |
| `-s`, `-server` | none    | Name server; same as an `@server` positional         |
| `-json`         | `false` | Emit the raw result instead of a table               |
| `-timeout`      | `5s`    | Per-query timeout                                    |
| `-fail-on-diff` | `false` | Exit `2` when the servers disagree (useful in CI)    |

Flags may appear anywhere, including after the names.

### Exit codes

| Code | Meaning                                              |
| ---- | ---------------------------------------------------- |
| `0`  | Ran successfully                                     |
| `1`  | Bad input, or the run could not start                |
| `2`  | Servers disagreed, and `-fail-on-diff` was set       |

So a propagation gate in CI is just:

```bash
dnspc check example.com:NS @8.8.8.8 @1.1.1.1 @9.9.9.9 --fail-on-diff
```

## Server

The same binary also serves the embedded web UI and a JSON API, if you want
the checker in a browser instead of a terminal.

```bash
dnspc serve                                                     # localhost:3000
docker run --rm -p 3000:3000 ghcr.io/jeliasson/dns-propagation-checker
docker compose up --build                                       # from a clone
```

On NixOS, `services.dnspc.enable = true;` runs it as a systemd unit under a
`DynamicUser` with no capabilities and a read-only filesystem. Its options
(`address`, `port`, `openFirewall`, `logLevel`, `clientIpHeader`, `trustedHops`,
`extraArgs`) are
in `flake.nix`.

| Flag                | Env                      | Default | Meaning                                              |
| ------------------- | ------------------------ | ------- | ---------------------------------------------------- |
| `-addr`             | `DNSPC_ADDR`             | `:3000` | Listen address                                       |
| `-timeout`          | none                     | `5s`    | Per-query DNS timeout                                |
| `-rate-burst`       | none                     | `20`    | Requests per window, per client                      |
| `-query-budget`     | none                     | `2048`  | DNS queries per window, per client                   |
| `-rate-window`      | none                     | `1m`    | Rate limit window                                    |
| `-client-ip-header` | `DNSPC_CLIENT_IP_HEADER` | unset   | Take the client IP from this header                  |
| `-trusted-hops`     | `DNSPC_TRUSTED_HOPS`     | `0`     | Trusted proxies appending to `X-Forwarded-For`       |
| `-log-level`        | `DNSPC_LOG_LEVEL`        | `info`  | `debug`, `info`, `warn` or `error`                   |

### Behind a reverse proxy

The request limit and query budget are per client. By default the client is
the address of the TCP connection, which behind a reverse proxy is the proxy
itself, so every visitor would share one budget. Tell the server where the
real client address is:

- **`-client-ip-header`** names a header a proxy sets and overwrites with the
  address it saw, such as Cloudflare's `CF-Connecting-IP`. It wins over
  `-trusted-hops`. Only use it if the server can be reached exclusively
  through that proxy: anyone who can connect directly can send the header
  themselves.
- **`-trusted-hops`** is the number of proxies in front of the server that
  append to `X-Forwarded-For`. The client is the entry that many places from
  the right. Entries further left were sent by the client and are ignored,
  so they cannot be used to get a fresh budget.

If the header is missing or does not hold a valid address, the server falls
back to `-trusted-hops`, and then to the connection address. IPv6 clients
are counted per `/64`, so one network cannot rotate through its addresses
for fresh budgets.

| Setup                                       | Setting                                     |
| ------------------------------------------- | ------------------------------------------- |
| Directly exposed                            | nothing                                     |
| One proxy, e.g. Traefik, Caddy or nginx     | `DNSPC_TRUSTED_HOPS=1`                      |
| Cloudflare Tunnel → Traefik (e.g. Coolify)  | `DNSPC_CLIENT_IP_HEADER=CF-Connecting-IP`, or `DNSPC_TRUSTED_HOPS=2` |

Behind Cloudflare Tunnel and Traefik there are two appending hops: Cloudflare
appends the client address and Traefik appends the address of `cloudflared`
(for example `X-Forwarded-For: <client>, fddf:...::1`). `-trusted-hops 1`
would therefore count every visitor as the tunnel. `CF-Connecting-IP` is
only trustworthy if the app is not published on any port or route that
bypasses Cloudflare.

`-trust-proxy` / `DNSPC_TRUST_PROXY` has been removed. It used the left-most
`X-Forwarded-For` entry, which the client controls. Use one of the settings
above instead.

### Public name servers only

The web UI and API only query public name servers, given as an IP address on
port 53. A hostname is rejected with `400` (`server "…" must be an IP
address`) without being looked up, so the service cannot be used to find out
which names exist on the network it runs in, or what they resolve to. So is
any other port, and any loopback, RFC 1918, link-local, CGNAT
(`100.64.0.0/10`), IETF protocol (`192.0.0.0/24`), benchmarking
(`198.18.0.0/15`), reserved (`240.0.0.0/4`), unique local (`fc00::/7`),
unspecified, multicast or broadcast address, and NAT64 (`64:ff9b::/96`) or
6to4 (`2002::/16`) addresses that embed one of these. The CLI has none of
these restrictions, since checking a local resolver by name or on another
port from your own machine is fine.

### API

`POST /api/query`

```bash
curl -s localhost:3000/api/query -H 'content-type: application/json' -d '{
  "servers": [{"name": "Google", "address": "8.8.8.8"},
              {"name": "Cloudflare", "address": "1.1.1.1"}],
  "records": [{"fqdn": "example.com", "type": "NS"}]
}' | jq
```

```json
{
  "records": [
    {
      "record": { "fqdn": "example.com", "type": "NS" },
      "answers": [
        {
          "server": { "name": "Google", "address": "8.8.8.8" },
          "values": ["a.iana-servers.net.", "b.iana-servers.net."],
          "rcode": "NOERROR",
          "duration_ms": 24
        }
      ],
      "diff": false
    }
  ],
  "diff": false,
  "duration_ms": 31
}
```

`servers` may be omitted to use the defaults. A server that cannot be reached
gets an `error` on its own answer rather than failing the request, and always
counts as a `diff`, since an unreachable server has not been shown to agree.

Other endpoints: `GET /api/defaults` (the UI's starting state and limits) and
`GET /healthz`.

Limits per request: 32 records, 16 servers, 64 KB body, and a total deadline
of the per-query timeout plus 5 s (10 s by default); queries still unfinished
at the deadline are reported as errors on their answers.

Limits per client: 20 requests/minute, and 2048 DNS queries/minute. A request
costs one query per server/record pair, so a maximum-size request (16 × 32)
costs 512 and a client can make four of those a minute. A request over either
limit gets `429` with `Retry-After`, and a request refused for its query cost
does not spend any budget.

## How it works

DNS queries are real DNS packets via [`miekg/dns`][miekg], sent in process.
Every record/server pair is queried concurrently (16 in flight), with a TCP
retry when a UDP reply comes back truncated.

Two answers agree when they carry the same response code and the same set of
records; the set is sorted first, so servers returning the same data in a
different order are not reported as a difference. `diff` on a record means at
least one server disagreed or did not answer.

The frontend is plain HTML, CSS and JavaScript in [`web/`](web/), compiled in
with `go:embed`. There is no build step and no framework. Configuration lives
in the URL as a base64 `?settings=` parameter, so a set of servers and records
can be shared as a link. That is the one idea worth keeping from the original
Vue version.

### Layout

```
cmd/dnspc            entry point
internal/resolve     DNS querying, validation, diffing
internal/server      HTTP handlers, rate limiting
internal/cli         check / serve / healthcheck commands
web                  embedded frontend
```

`flake.nix` and `package.nix` carry the nix package, the devshell and the
NixOS module.

### Development

```bash
make test     # go test ./...
make race     # with the race detector
make lint     # go vet + gofmt check
make cover    # coverage summary
make docker   # build the scratch image and print its size
```

With nix, `nix develop` gives you Go and `gopls`, and `nix flake check` builds
the package, which runs the test suite in its check phase.

The resolver tests spin up an in-process DNS server on loopback, so the suite
needs no network.

Pull requests get a [Bruk](bruk.yml) preview of the web UI.

## History

This started in 2019 as a Nuxt/Vue app whose Express backend shelled out to
`dig` through `shelljs`, serialised over a ~1 GB Debian image. It was rewritten
in Go in 2026 with vibes.

## Licence

[MIT](LICENCE.md)

[miekg]: https://github.com/miekg/dns
