// Package ginipwho is Gin middleware for the IPWho.org IP geolocation API. It
// is the Gin adapter of github.com/lavrox/ipwho-integration-gin, and behaves
// the same way, with one difference: the visitor's address comes from Gin's
// own Context.ClientIP, so set your proxies with Engine.SetTrustedProxies.
//
// Gin trusts every proxy by default, which would let a visitor choose their
// address. While it does, forwarded headers are ignored here.
//
// API reference: https://www.ipwho.org/docs
package ginipwho

import (
	"errors"
	"fmt"
	"log"
	"net/http"
	"strings"
	"sync/atomic"
	"time"

	"github.com/gin-gonic/gin"
	ipwho "github.com/lavrox/ipwho-integration-gin"
)

// Config sets up the middleware. The zero value of each field means its
// default. The fields are those of ipwho.Config, with Gin's context.
type Config struct {
	// APIKey defaults to the IPWHO_API_KEY environment variable.
	APIKey string
	// Timeout is the longest a request waits for a lookup. Default 1.5 s.
	Timeout time.Duration
	// CacheTTL is how long an answer is kept. Default 24 hours.
	CacheTTL time.Duration
	// MaxEntries is the most addresses kept in memory. Default 10,000.
	MaxEntries int
	// ClientIP returns the visitor's address, in place of Context.ClientIP.
	ClientIP func(*gin.Context) string
	// Skip returns true to make no lookup for a request.
	Skip func(*gin.Context) bool
	// OnError receives failed lookups. Default: log.Print.
	OnError func(*ipwho.LookupError)
	// Transport replaces http.DefaultTransport, for tests or an outbound proxy.
	Transport http.RoundTripper
}

// New returns the middleware that looks up each request's visitor. Add it with
// engine.Use before your routes, and read the result with Get. It never fails
// the request: with no answer, the fields are empty and Error says why.
func New(engine *gin.Engine, cfg Config) (gin.HandlerFunc, error) {
	if engine == nil {
		return nil, errors.New("ipwho: New needs your *gin.Engine")
	}
	onError := cfg.OnError
	if onError == nil {
		onError = func(err *ipwho.LookupError) { log.Print(err) }
	}
	client, err := ipwho.New(ipwho.Config{
		APIKey:     cfg.APIKey,
		Timeout:    cfg.Timeout,
		CacheTTL:   cfg.CacheTTL,
		MaxEntries: cfg.MaxEntries,
		OnError:    onError,
		Transport:  cfg.Transport,
	})
	if err != nil {
		return nil, err
	}

	var warned atomic.Bool
	warnTrustsAll := func() {
		if !warned.CompareAndSwap(false, true) {
			return
		}
		defer func() { _ = recover() }()
		onError(ipwho.NewLookupError("gin_trusts_all_proxies", 0,
			"Gin trusts every proxy (its default), so forwarded headers are ignored and the connection's address is used (a unix socket has none). "+
				"Call SetTrustedProxies with your proxies' addresses, or SetTrustedProxies(nil) if you have none."))
	}

	address := func(c *gin.Context) string {
		if cfg.ClientIP != nil {
			return cfg.ClientIP(c)
		}
		ip, peer := c.ClientIP(), c.RemoteIP()
		if ip == peer || !trustsAnyPeer(engine, c) {
			return ip
		}
		warnTrustsAll()
		return peer
	}

	return func(c *gin.Context) {
		var info ipwho.Info
		if cfg.Skip != nil && cfg.Skip(c) {
			info = ipwho.Info{Error: ipwho.CodeSkipped}
		} else {
			info = client.ForRequest(c.Request, address(c))
		}
		c.Request = c.Request.WithContext(ipwho.NewContext(c.Request.Context(), info))
	}, nil
}

// Addresses nobody's proxy has (documentation ranges): two to connect from, one
// a visitor claims, and one a proxy adds after the claim.
var strangers = []string{"203.0.113.1:1", "[2001:db8::1]:1"}

const (
	claimed  = "192.0.2.77"
	appended = "198.51.100.9"
)

// trustsAnyPeer reports whether Gin would believe what a visitor wrote in a
// forwarded header. Gin does not say, so it is asked with a made-up request: a
// claim with one more address after it, as a proxy would send it on. Gin takes
// the claim only if it trusts every address in the chain.
//
// A unix socket is probed too. Gin trusts whoever connects to it, but that is
// usually a proxy which passes on what the visitor wrote.
func trustsAnyPeer(engine *gin.Engine, c *gin.Context) bool {
	for _, stranger := range strangers {
		request := c.Request.Clone(c.Request.Context())
		request.RemoteAddr = stranger
		for _, header := range engine.RemoteIPHeaders {
			// TrustedPlatform is your own explicit choice, so it is left alone.
			if !strings.EqualFold(header, engine.TrustedPlatform) {
				request.Header.Set(header, claimed+", "+appended)
			}
		}
		probe := c.Copy()
		probe.Request = request
		if probe.ClientIP() == claimed {
			return true
		}
	}
	return false
}

// Get returns what the middleware found. ok is false when the middleware did
// not run for this request.
func Get(c *gin.Context) (info ipwho.Info, ok bool) {
	return ipwho.FromContext(c.Request.Context())
}

type rule struct {
	blockUnknown bool
	status       int
	onBlock      gin.HandlerFunc
}

// RuleOption changes a country rule.
type RuleOption func(*rule)

// BlockUnknown refuses visitors whose country is unknown. The default is to
// let them through.
func BlockUnknown() RuleOption { return func(r *rule) { r.blockUnknown = true } }

// Status sets the status of a refusal: 400 to 599, default 403.
func Status(code int) RuleOption { return func(r *rule) { r.status = code } }

// OnBlock sends your own response to a refused request. The chain is already
// aborted. If it sends nothing, the default refusal is sent.
func OnBlock(h gin.HandlerFunc) RuleOption { return func(r *rule) { r.onBlock = h } }

// BlockCountries returns middleware that refuses visitors from the listed
// countries. It goes after the middleware from New.
func BlockCountries(codes []string, options ...RuleOption) (gin.HandlerFunc, error) {
	list, err := ipwho.BlockList(codes)
	if err != nil {
		return nil, err
	}
	return gate(list, options)
}

// AllowCountries returns middleware that lets through only visitors from the
// listed countries, and, unless BlockUnknown is given, visitors whose country
// is unknown.
func AllowCountries(codes []string, options ...RuleOption) (gin.HandlerFunc, error) {
	list, err := ipwho.AllowList(codes)
	if err != nil {
		return nil, err
	}
	return gate(list, options)
}

// Must panics if a rule could not be built. Use it at start-up.
func Must(handler gin.HandlerFunc, err error) gin.HandlerFunc {
	if err != nil {
		panic(err)
	}
	return handler
}

func gate(list ipwho.Countries, options []RuleOption) (gin.HandlerFunc, error) {
	settings := rule{status: http.StatusForbidden}
	for _, option := range options {
		option(&settings)
	}
	if settings.status < 400 || settings.status > 599 {
		return nil, fmt.Errorf("ipwho: Status must be from 400 to 599, not %d (use OnBlock to redirect)", settings.status)
	}
	return func(c *gin.Context) {
		info, ok := Get(c)
		if !ok {
			log.Print("ipwho: a country rule ran without the lookup, so the request was refused. Add the middleware from ginipwho.New before it.")
			c.AbortWithStatus(http.StatusInternalServerError)
			return
		}
		if !list.Refuses(info.CountryCode, settings.blockUnknown) {
			return
		}
		// In Gin, returning is not enough: the chain goes on unless aborted.
		c.Abort()
		c.Header("Cache-Control", "private, no-store")
		if settings.onBlock != nil {
			before := c.Writer.Status()
			settings.onBlock(c)
			if c.Writer.Written() || c.Writer.Status() != before {
				return
			}
		}
		c.String(settings.status, ipwho.Refusal)
	}, nil
}
