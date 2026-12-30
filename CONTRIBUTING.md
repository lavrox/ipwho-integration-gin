# Contributing

Notes for maintainers. To use the package, see the [README](README.md).

Product keywords: `lavrox`, `ipwho`, `geoip`, `ip-geolocation`. A Go module has no metadata file, so set these as the repository's topics when it is made public.

## Two modules

- the root: `github.com/lavrox/ipwho-integration-gin`, package `ipwho`, standard library only;
- `ginipwho/`: the Gin adapter, with its own `go.mod`.

A separate module, not only a separate package, so that `net/http` users don't get Gin in their `go.mod` graph, and don't get Gin's minimum Go version with it. The `replace` line in `ginipwho/go.mod` is for work inside this repository; Go ignores it in projects that use the module.

## Development

```bash
go test -race ./...                      # a real net/http app against a stand-in API
(cd ginipwho && go test -race ./...)     # the same with a real Gin app
scripts/check-install.sh                 # scratch programs that use both modules
```

CI (`.github/workflows/ci.yml`) runs these on every pull request, on Go 1.26 and 1.27 with Gin 1.12 and 1.13. It has no API key and makes no calls to api.ipwho.org.

`testdata/reply-91.0.0.1.json` is a reply captured from the live API.

`ginipwho` decides whether Gin trusts every proxy by asking `Context.ClientIP` about a made-up request, because Gin does not expose the setting. Run its tests against each new Gin release.

## Releasing

Go has no registry: a release is a pair of tags on `main`, and the repository must be public for others to fetch it (while it is private, `go` needs `GOPRIVATE=github.com/lavrox/*`).

1. Set `Version` in `ipwho.go` and the root module's version in `ginipwho/go.mod`.
2. From a fresh clone of `main`, run the tests above.
3. Tag both modules on the same commit: `git tag v0.1.0 && git tag ginipwho/v0.1.0 && git push origin v0.1.0 ginipwho/v0.1.0`.

Before the first release, delete the "Until the first release" paragraph and its commands from the README.

## Layout

`ipwho.go`, `address.go`, `rules.go` (the `net/http` middleware) · `ginipwho/ginipwho.go` (Gin) · `example/`, `ginipwho/example/` · `testdata/` · `scripts/check-install.sh`.
