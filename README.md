# IPWho.org for Gin and net/http

IP geolocation middleware for [Gin](https://gin-gonic.com) and Go's `net/http`, using the [IPWho.org](https://www.ipwho.org) IP geolocation API. Add one line and each request carries the visitor's country, currency, time zone and VPN and Tor flags. Block or allow countries with one more.

The `net/http` middleware uses the standard library only. The Gin adapter is a module of its own, so projects without Gin don't get it. Tested with Go 1.26 and 1.27, and Gin 1.12 and 1.13.

## Install

```bash
go get github.com/lavrox/ipwho-integration-gin/ginipwho   # Gin
go get github.com/lavrox/ipwho-integration-gin            # net/http only
```

Until the first release, install from GitHub: `go get github.com/lavrox/ipwho-integration-gin@main` for `net/http`. The Gin adapter can't be fetched that way before the first release tag, so use a copy of the repository next to your project:

```bash
git clone https://github.com/lavrox/ipwho-integration-gin ../ipwho-integration-gin
go mod edit -require=github.com/lavrox/ipwho-integration-gin/ginipwho@v0.1.0 \
  -replace=github.com/lavrox/ipwho-integration-gin=../ipwho-integration-gin \
  -replace=github.com/lavrox/ipwho-integration-gin/ginipwho=../ipwho-integration-gin/ginipwho
# after importing ginipwho in your code:
go mod tidy
```

## Set up

Get an API key from the [free plan](https://www.ipwho.org/free-plan) (2,000 lookups a day, no card), and keep it on your server:

```bash
export IPWHO_API_KEY=your-key
```

## Use

With Gin:

```go
import (
	"github.com/gin-gonic/gin"
	"github.com/lavrox/ipwho-integration-gin/ginipwho"
)

r := gin.Default()
if err := r.SetTrustedProxies(nil); err != nil { // see "Behind a proxy"
	log.Fatal(err)
}

r.Static("/static", "./public") // registered before the middleware: no lookups, and no country rules

lookup, err := ginipwho.New(r, ginipwho.Config{})
if err != nil {
	log.Fatal(err)
}
r.Use(lookup) // before your routes

r.GET("/", func(c *gin.Context) {
	info, _ := ginipwho.Get(c)
	c.JSON(200, gin.H{"country": info.CountryCode, "currency": info.Currency,
		"timezone": info.Timezone, "vpn": info.IsVPN})
})

shop := r.Group("/shop", ginipwho.Must(ginipwho.BlockCountries([]string{"AQ"})))
members := r.Group("/members", ginipwho.Must(ginipwho.AllowCountries([]string{"AU", "NZ"})))
```

With `net/http`:

```go
import ipwho "github.com/lavrox/ipwho-integration-gin"

client, err := ipwho.New(ipwho.Config{})
if err != nil {
	log.Fatal(err)
}
noAQ := ipwho.Must(ipwho.BlockCountries([]string{"AQ"}))

mux := http.NewServeMux()
mux.HandleFunc("/{$}", func(w http.ResponseWriter, r *http.Request) {
	info, _ := ipwho.FromContext(r.Context())
	fmt.Fprintln(w, info.CountryCode, info.Currency, info.Timezone)
})
mux.Handle("/shop/", noAQ(shopHandler)) // wrap the handler you register

log.Fatal(http.ListenAndServe(":8080", client.Middleware(mux)))
```

The import path ends in `ipwho-integration-gin`; the package is named `ipwho`.

## What `Info` holds

For the address `91.0.0.1`:

| Field | Example | |
| --- | --- | --- |
| `IP` | `"91.0.0.1"` | The public address that was looked up. |
| `CountryCode` | `"DE"` | Two-letter country code. |
| `Country` | `"Germany"` | |
| `IsEU` | `true` | Is the country in the EU. A `*bool`. |
| `Currency` | `"EUR"` | The currency of the country. |
| `Timezone` | `"Europe/Berlin"` | IANA time zone name. |
| `IsVPN` | `false` | VPN flag. A `*bool`. |
| `IsTor` | `false` | Tor flag. A `*bool`. |
| `Data` | `{"geoLocation": …, "timezone": …, "currency": …, "security": …}` | The API's reply as JSON, with its own key names (for example `postal_Code`). |
| `Error` | `""` | Why there is no answer, if there is none. |

Any field can be unknown: an empty string, or a `nil` pointer. The API often has no region or city. Location from an IP address is an estimate, and a visitor using a VPN can appear to be in another country. The VPN and Tor flags are basic signals, not a fraud check.

## Block or allow countries

With Gin:

```go
r.Use(ginipwho.Must(ginipwho.BlockCountries([]string{"AQ"})))                            // 403 for these
r.Use(ginipwho.Must(ginipwho.BlockCountries([]string{"AQ"}, ginipwho.Status(451))))      // your own status
r.Use(ginipwho.Must(ginipwho.AllowCountries([]string{"AU"}, ginipwho.BlockUnknown())))   // only these
r.Use(ginipwho.Must(ginipwho.BlockCountries([]string{"AQ"},
	ginipwho.OnBlock(func(c *gin.Context) { c.Redirect(302, "/not-available") })))) // your own response
```

With `net/http`, the same names are in `ipwho`, each returns a wrapper for a handler, and `OnBlock` takes an `http.Handler`. To cover the whole app, wrap the mux: `client.Middleware(noAQ(mux))`.

Rules go after the lookup. A rule that runs without it refuses the request with a 500 and logs why. `BlockCountries` and `AllowCountries` return an error for a list that can't be right; `Must` panics on it at start-up. A custom response that sends nothing gets the default refusal. A refusal is marked `Cache-Control: private, no-store`. If a CDN or page cache answers without running your app, your rules don't run, so don't let it cache the pages you guard.

**What a rule does not cover.** It covers the handlers it wraps, or the Gin routes and groups it is added to. Anything that answers before it runs (authentication or other middleware added earlier) and any route registered outside it is not covered.

A rule checks the request before your handler runs. A refused WebSocket or streaming request gets the ordinary refusal and is never upgraded or started; a connection that is already open is not checked again.

## When there is no answer

**By default, a visitor whose country is unknown is let through**, by both `BlockCountries` and `AllowCountries`. This includes the case where your daily lookups have run out. Add `BlockUnknown()` to refuse unknown visitors instead. That also refuses visitors on your own machine or private network, and every new visitor while lookups can't be made.

A country that is already known stays known: if a later lookup for that address fails or is refused, the last answer is used.

A failed lookup never fails the request (a panic in your own `ClientIP` or `Skip` is handled by your server's or Gin's recovery). `Info.Error` says what happened:

| `Error` | Meaning |
| --- | --- |
| `no_public_ip` | The address is private, local or missing. Nothing was sent. |
| `not_found` | The API does not recognise the address. |
| `skipped` | Your `Skip` function returned true. |
| `timeout`, `network_error`, `bad_response`, `http_500`, `runtime_unavailable` and similar | The lookup failed. It is tried again after a minute. |
| `invalid_api_key`, `missing_entitlement`, `rate_limit_exceeded`, `burst_limit_exceeded` and other [API refusals](https://www.ipwho.org/docs/gettingstarted/errors) (401, 403, 429) | The API refused. The middleware stops calling for a minute (a second for the burst limit), then tries again. |

Failures are printed with `log.Print`. Set `OnError` to send them elsewhere. Your key is never in them.

## Behind a proxy

### Gin

The middleware looks up [`c.ClientIP()`](https://pkg.go.dev/github.com/gin-gonic/gin#Context.ClientIP), which follows Gin's own settings. **Gin trusts every proxy until you say otherwise**, which would let a visitor choose their own address with an `X-Forwarded-For` header. While it does, this middleware ignores forwarded headers, uses the connection's address, and says so once through `OnError`; behind a proxy that means you get no country, or the proxy's country. A unix socket has no address, so there you get no country. Say which proxies are yours:

```go
r.SetTrustedProxies([]string{"10.0.0.0/8"}) // your load balancer's addresses
r.SetTrustedProxies(nil)                     // no proxy
```

**On a unix socket** (nginx in front of `RunUnix`, for example), Gin trusts whoever connects, without it being in the list. If that one proxy is the only one, call `r.SetTrustedProxies(nil)` and Gin takes the last address in `X-Forwarded-For`, the one your proxy added; with a CDN in front of it, list the CDN's ranges. Your proxy must write that header.

Leave one of yours out, and every visitor looks like that proxy: you get no country, or the proxy's country, with no error for the latter. Trust too many, and a visitor can choose their own address and get past your rules. Where your host puts the address in its own header, set Gin's `TrustedPlatform`:

```go
r.TrustedPlatform = gin.PlatformCloudflare // only if Cloudflare is in front and the app can't be reached another way
```

From a trusted proxy, Gin reads `X-Forwarded-For` first, then `X-Real-IP`. If your proxy writes only `X-Real-IP` and passes a visitor's `X-Forwarded-For` through, the visitor can choose their address, so name the header your proxy writes:

```go
r.RemoteIPHeaders = []string{"X-Real-IP"} // only if your proxy sets it on every request
```

Gin does not read an address with a port (`203.0.113.7:5555`) in `X-Forwarded-For`, and goes on to `X-Real-IP`, which a visitor can send if your proxy does not set it. If your proxy writes ports, set `ClientIP`.

### net/http

`net/http` has no trusted-proxy setting, so by default the connection's address is used and forwarded headers are ignored. Behind a proxy or load balancer, set `TrustedProxies` to the number of proxies you control:

```go
client, err := ipwho.New(ipwho.Config{TrustedProxies: 1})
```

The visitor's address is counted that far from the right of `X-Forwarded-For`. Too low, and every visitor looks like your proxy: you get no country, or the proxy's country, with no error for the latter. Too high, and a visitor can choose their own address and get past your rules. With no proxy, leave it at 0. On a host that puts the address in its own header, set `ClientIP`:

```go
ipwho.Config{ClientIP: func(r *http.Request) string { return r.Header.Get("CF-Connecting-IP") }} // only if Cloudflare is in front
```

The guide to [a visitor's real IP address](https://www.ipwho.org/guides/get-visitor-ip-address) covers common hosts.

## Lookups and caching

Each new visitor address uses one lookup (IPv6 addresses in the same /64 share one). The answer is kept in memory for 24 hours, and requests that arrive together share one lookup. A restart empties the cache, and each process keeps its own. At most 100 lookups run at once. Bots have IP addresses too, so count their traffic when you choose a plan.

## Options

`ipwho.Config` and `ginipwho.Config`. The zero value of each field means its default.

| Field | Default | |
| --- | --- | --- |
| `APIKey` | `IPWHO_API_KEY` | Sent in the `X-API-Key` header, never in the URL. |
| `Timeout` | 1.5 s | Longest a request waits for a lookup. A `time.Duration`. |
| `CacheTTL` | 24 hours | How long an answer is kept. |
| `MaxEntries` | 10,000 | Most addresses kept in memory. |
| `TrustedProxies` | 0 | `net/http` only. Gin uses `SetTrustedProxies`. |
| `ClientIP` | the rules above | Where the visitor's address comes from. It takes a `*http.Request`, or a `*gin.Context` with Gin. |
| `Skip` | none | Return true to make no lookup. Country rules then treat the country as unknown. Compare `r.URL.Path`, or `c.Request.URL.Path` with Gin: `c.FullPath()` is empty for a path with no route. |
| `OnError` | `log.Print` | Receives a `*ipwho.LookupError` with `Code` and `Status`. |
| `Transport` | `http.DefaultTransport` | For tests or an outbound proxy. |

Make one client (or one `ginipwho.New`) and share it: each has its own cache. `client.Lookup(ip)` looks up one address outside a request.

## Your tests

A key is needed to start, and any value will do in tests: requests from `httptest` come from private or documentation addresses, which are never sent. Their country is unknown, so a rule with `BlockUnknown()` refuses them.

## Privacy

The middleware sends visitors' IP addresses to IPWho.org. IP addresses can be personal data, so say so in your privacy notice.

## Links

- [IPWho.org](https://www.ipwho.org)
- [Free API key](https://www.ipwho.org/free-plan)
- [API documentation](https://www.ipwho.org/docs)
- [Source](https://github.com/lavrox/ipwho-integration-gin)

Built and run by [Lavrox](https://lavrox.com). MIT licence.
