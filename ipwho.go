// Package ipwho is net/http middleware for the IPWho.org IP geolocation API.
// Each request carries the visitor's country, currency, time zone and VPN and
// Tor flags, and countries can be blocked or allowed. It uses the standard
// library only. The Gin adapter is a module of its own:
// github.com/lavrox/ipwho-integration-gin/ginipwho.
//
// API reference: https://www.ipwho.org/docs
package ipwho

import (
	"bytes"
	"container/list"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// Version is the version of this package, sent in the User-Agent header.
const Version = "0.1.0"

const (
	apiURL    = "https://api.ipwho.org/ip/"
	apiFields = "geoLocation,timezone,currency,security"
	userAgent = "ipwho-gin/" + Version

	maxBody = 1 << 20
	// The most lookups running at once, so that a transport or name server
	// that hangs can't pile them up without limit.
	maxInFlight = 100
)

// The values of Info.Error that are set by this package. The API's own error
// codes (such as "invalid_api_key") and "http_<status>" can appear too.
const (
	CodeNoPublicIP  = "no_public_ip"
	CodeSkipped     = "skipped"
	CodeNotFound    = "not_found"
	CodeTimeout     = "timeout"
	CodeNetwork     = "network_error"
	CodeBadResponse = "bad_response"
)

// Info is what is known about a request's visitor. An empty string or a nil
// pointer means "not known".
type Info struct {
	// IP is the public address that was looked up.
	IP          string `json:"ip"`
	CountryCode string `json:"countryCode"`
	Country     string `json:"country"`
	// IsEU is nil when there is no country code.
	IsEU     *bool  `json:"isEU"`
	Currency string `json:"currency"`
	// Timezone is the IANA time zone name.
	Timezone string `json:"timezone"`
	IsVPN    *bool  `json:"isVpn"`
	IsTor    *bool  `json:"isTor"`
	// Data is the API's "data" object with its own key names, without
	// timezone.current_time.
	Data json.RawMessage `json:"data"`
	// Error says why there is no answer. It is empty when there is one.
	Error string `json:"error"`
}

func (i Info) clone() Info {
	i.IsEU = cloneBool(i.IsEU)
	i.IsVPN = cloneBool(i.IsVPN)
	i.IsTor = cloneBool(i.IsTor)
	i.Data = bytes.Clone(i.Data)
	return i
}

func cloneBool(b *bool) *bool {
	if b == nil {
		return nil
	}
	v := *b
	return &v
}

// LookupError is what OnError receives. It never holds the API key or the
// error from the HTTP client.
type LookupError struct {
	Code    string
	Status  int // the HTTP status, or 0
	message string
}

// NewLookupError builds a LookupError. It is for adapters.
func NewLookupError(code string, status int, message string) *LookupError {
	return &LookupError{Code: code, Status: status, message: message}
}

func (e *LookupError) Error() string {
	if e.message != "" {
		return "ipwho: " + e.message
	}
	if e.Status != 0 {
		return fmt.Sprintf("ipwho: lookup failed (%s, HTTP %d)", e.Code, e.Status)
	}
	return fmt.Sprintf("ipwho: lookup failed (%s)", e.Code)
}

// Config sets up a Client. The zero value of each field means its default.
type Config struct {
	// APIKey defaults to the IPWHO_API_KEY environment variable.
	APIKey string
	// Timeout is the longest a request waits for a lookup. Default 1.5 s.
	Timeout time.Duration
	// CacheTTL is how long an answer is kept. Default 24 hours.
	CacheTTL time.Duration
	// MaxEntries is the most addresses kept in memory. Default 10,000.
	MaxEntries int
	// TrustedProxies is the number of proxies you control in front of the
	// app. The visitor's address is counted that far from the right of
	// X-Forwarded-For. Default 0: forwarded headers are ignored.
	TrustedProxies int
	// ClientIP returns the visitor's address, in place of TrustedProxies.
	ClientIP func(*http.Request) string
	// Skip returns true to make no lookup for a request.
	Skip func(*http.Request) bool
	// OnError receives failed lookups. Default: log.Print.
	OnError func(*LookupError)
	// Transport replaces http.DefaultTransport, for tests or an outbound proxy.
	Transport http.RoundTripper
}

// Client looks up visitors and keeps the answers. Create one with New and use
// it for every request. It is safe for use by many goroutines.
type Client struct {
	setKey     func(http.Header) // a closure, so that printing a Client can't show the key
	http       *http.Client
	timeout    time.Duration
	ttl        time.Duration
	maxEntries int
	trusted    int
	clientIP   func(*http.Request) string
	skip       func(*http.Request) bool
	onError    func(*LookupError)
	slots      chan struct{}
	warned     atomic.Bool

	mu          sync.Mutex
	entries     map[string]*list.Element // each holds an *entry
	order       *list.List               // oldest at the front
	pausedUntil time.Time                // after a refusal that would only repeat
	pausedCode  string
}

type entry struct {
	key     string
	result  Info
	known   *Info // the last real answer
	expires time.Time
	pending *pending // set while a lookup is running
}

type pending struct {
	done   chan struct{}
	result Info
}

// String keeps the client's insides out of logs.
func (c *Client) String() string { return "ipwho.Client" }

// GoString does the same for %#v.
func (c *Client) GoString() string { return c.String() }

// New checks the configuration and returns a Client.
func New(cfg Config) (*Client, error) {
	key := cfg.APIKey
	if key == "" {
		key = os.Getenv("IPWHO_API_KEY")
	}
	key = strings.TrimSpace(key)
	if key == "" {
		return nil, errors.New("ipwho: set IPWHO_API_KEY or Config.APIKey. Free key: https://www.ipwho.org/free-plan")
	}
	if strings.ContainsFunc(key, func(r rune) bool { return r < ' ' || r == 0x7f }) {
		return nil, errors.New("ipwho: the API key has a line break or another control character in it")
	}
	// A bare number is nanoseconds: Timeout: 1500 would time out every lookup.
	for _, d := range []struct {
		name  string
		value time.Duration
	}{{"Timeout", cfg.Timeout}, {"CacheTTL", cfg.CacheTTL}} {
		if d.value < 0 || (d.value > 0 && d.value < time.Millisecond) {
			return nil, fmt.Errorf("ipwho: %s must be at least a millisecond (write it as, for example, 1500 * time.Millisecond)", d.name)
		}
	}
	if cfg.MaxEntries < 0 {
		return nil, errors.New("ipwho: MaxEntries must not be negative")
	}
	if cfg.TrustedProxies < 0 {
		return nil, errors.New("ipwho: TrustedProxies must not be negative")
	}
	if cfg.TrustedProxies > 0 && cfg.ClientIP != nil {
		return nil, errors.New("ipwho: set TrustedProxies or ClientIP, not both")
	}

	c := &Client{
		setKey:     func(h http.Header) { h.Set("X-API-Key", key) },
		timeout:    cfg.Timeout,
		ttl:        cfg.CacheTTL,
		maxEntries: cfg.MaxEntries,
		trusted:    cfg.TrustedProxies,
		clientIP:   cfg.ClientIP,
		skip:       cfg.Skip,
		onError:    cfg.OnError,
		slots:      make(chan struct{}, maxInFlight),
		entries:    make(map[string]*list.Element),
		order:      list.New(),
		http: &http.Client{
			Transport: cfg.Transport,
			// A redirect is refused, so the key can't be sent anywhere else.
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		},
	}
	if c.timeout == 0 {
		c.timeout = 1500 * time.Millisecond
	}
	if c.ttl == 0 {
		c.ttl = 24 * time.Hour
	}
	if c.maxEntries == 0 {
		c.maxEntries = 10_000
	}
	if c.onError == nil {
		c.onError = func(err *LookupError) { log.Print(err) }
	}
	return c, nil
}

type contextKey struct{}

// NewContext returns a context that carries info. It is for adapters and tests.
func NewContext(ctx context.Context, info Info) context.Context {
	return context.WithValue(ctx, contextKey{}, info)
}

// FromContext returns what the middleware found. ok is false when the
// middleware did not run for this request.
func FromContext(ctx context.Context) (info Info, ok bool) {
	info, ok = ctx.Value(contextKey{}).(Info)
	return info, ok
}

// Middleware looks up each request's visitor before calling next. It never
// fails the request: with no answer, the fields are empty and Error says why.
// Read the result with FromContext(r.Context()).
func (c *Client) Middleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var info Info
		if c.skip != nil && c.skip(r) {
			info = Info{Error: CodeSkipped}
		} else {
			info = c.ForRequest(r, c.addressOf(r))
		}
		next.ServeHTTP(w, r.WithContext(NewContext(r.Context(), info)))
	})
}

func (c *Client) addressOf(r *http.Request) string {
	if c.clientIP != nil {
		return c.clientIP(r)
	}
	if c.trusted == 0 {
		return r.RemoteAddr
	}
	var chain []string
	for _, line := range r.Header.Values("X-Forwarded-For") {
		chain = append(chain, strings.Split(line, ",")...)
	}
	chain = append(chain, r.RemoteAddr)
	return chain[max(len(chain)-1-c.trusted, 0)]
}

// ForRequest is Lookup for the visitor of r, whose address is ip. It also
// warns, once, when a forwarded request has no public address. It is for
// adapters; most programs use Middleware.
func (c *Client) ForRequest(r *http.Request, ip string) Info {
	info := c.Lookup(ip)
	// A forwarded request with no public address usually means a proxy setting
	// is wrong, and then no visitor's country is ever known.
	if info.Error == CodeNoPublicIP && r.Header.Get("X-Forwarded-For") != "" && c.warned.CompareAndSwap(false, true) {
		c.report(NewLookupError(CodeNoPublicIP, 0,
			"no public address for a forwarded request. Check your trusted proxy setting or ClientIP."))
	}
	return info
}

// Lookup returns what is known about one address, from the cache or from the
// API. A port, brackets or a zone ID are removed first. Private and reserved
// addresses are not sent.
func (c *Client) Lookup(ip string) Info {
	addr, ok := publicAddr(ip)
	if !ok {
		return Info{Error: CodeNoPublicIP}
	}
	info := c.find(cacheKey(addr), addr.String()).clone()
	// Addresses in one IPv6 block share an answer, so put this one on it.
	info.IP = addr.String()
	return info
}

func (c *Client) find(key, ip string) Info {
	c.mu.Lock()
	element, found := c.entries[key]
	var e *entry
	if found {
		e = element.Value.(*entry)
		// Requests that arrive together share one lookup.
		if p := e.pending; p != nil {
			c.mu.Unlock()
			<-p.done
			return p.result
		}
		if time.Now().Before(e.expires) {
			result := e.result
			c.mu.Unlock()
			return result
		}
	}
	// The last real answer is used when a new lookup can't be made, so a
	// failure doesn't turn a known country into an unknown one.
	if time.Now().Before(c.pausedUntil) {
		result := Info{Error: c.pausedCode}
		if e != nil && e.known != nil {
			result = *e.known
		}
		c.mu.Unlock()
		return result
	}
	p := &pending{done: make(chan struct{})}
	if found {
		c.order.MoveToBack(element)
	} else {
		e = &entry{key: key}
		c.entries[key] = c.order.PushBack(e)
		if c.order.Len() > c.maxEntries {
			oldest := c.order.Remove(c.order.Front()).(*entry)
			delete(c.entries, oldest.key)
		}
	}
	e.pending = p
	c.mu.Unlock()

	go c.refresh(e, p, ip)
	<-p.done
	return p.result
}

func (c *Client) refresh(e *entry, p *pending, ip string) {
	o := c.fetch(ip)

	c.mu.Lock()
	result := o.result
	if o.answered {
		e.known = &o.result
	} else if e.known != nil {
		result = *e.known
	}
	e.result = result
	e.expires = time.Now().Add(o.ttl) // a ttl of 0 means "ask again next time"
	e.pending = nil
	c.mu.Unlock()

	p.result = result
	close(p.done)
	if o.failure != nil {
		c.report(o.failure)
	}
}

// report calls the user's error hook. A hook that panics must not take the
// program or the request with it.
func (c *Client) report(err *LookupError) {
	defer func() { _ = recover() }()
	c.onError(err)
}

type outcome struct {
	result   Info
	ttl      time.Duration
	answered bool
	failure  *LookupError
}

func failed(code string, ttl time.Duration, status int) outcome {
	return outcome{result: Info{Error: code}, ttl: ttl, failure: NewLookupError(code, status, "")}
}

func (c *Client) fetch(ip string) outcome {
	r := c.request(ip)
	if r.err != nil {
		// The error itself is not passed on: it could carry request details.
		var netErr net.Error
		if errors.Is(r.err, context.DeadlineExceeded) || (errors.As(r.err, &netErr) && netErr.Timeout()) {
			return failed(CodeTimeout, time.Minute, 0)
		}
		return failed(CodeNetwork, time.Minute, 0)
	}

	var body map[string]json.RawMessage
	if json.Unmarshal(r.body, &body) != nil {
		body = nil
	}
	success := string(body["success"])
	if r.status == http.StatusOK && success == "true" {
		if result, ok := answer(body["data"]); ok {
			return outcome{result: result, ttl: c.ttl, answered: true}
		}
	}
	// Only the API's own "no such address" reply counts. Any other 404 (a proxy
	// or routing fault) is a failure that is tried again.
	if r.status == http.StatusNotFound && success == "false" {
		return outcome{result: Info{Error: CodeNotFound}, ttl: c.ttl, answered: true}
	}

	var code string
	if json.Unmarshal(body["error"], &code) != nil || code == "" {
		if r.status == http.StatusOK {
			code = CodeBadResponse
		} else {
			code = fmt.Sprintf("http_%d", r.status)
		}
	}
	switch r.status {
	case http.StatusUnauthorized, http.StatusForbidden, http.StatusTooManyRequests:
		c.pause(code)
		return failed(code, 0, r.status)
	}
	return failed(code, time.Minute, r.status)
}

func (c *Client) pause(code string) {
	wait := time.Minute
	if code == "burst_limit_exceeded" {
		wait = time.Second
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	// A short pause arriving late must not cut a longer one.
	if until := time.Now().Add(wait); until.After(c.pausedUntil) {
		c.pausedUntil, c.pausedCode = until, code
	}
}

type reply struct {
	status int
	body   []byte
	err    error
}

// request makes one call with a time limit that holds for connecting and for
// the body, even if the transport ignores the context.
func (c *Client) request(ip string) reply {
	ctx, cancel := context.WithTimeout(context.Background(), c.timeout)
	defer cancel()

	select {
	case c.slots <- struct{}{}:
	case <-ctx.Done():
		return reply{err: ctx.Err()}
	}
	done := make(chan reply, 1)
	go func() {
		r := reply{err: errors.New("the transport did not return")}
		defer func() {
			_ = recover() // a transport that panics is a network error
			<-c.slots
			done <- r
		}()
		r = c.roundTrip(ctx, ip)
	}()

	select {
	case r := <-done:
		return r
	case <-ctx.Done():
		return reply{err: ctx.Err()}
	}
}

func (c *Client) roundTrip(ctx context.Context, ip string) reply {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, apiURL+ip+"?get="+apiFields, nil)
	if err != nil {
		return reply{err: err}
	}
	// The key goes in a header, never in the URL.
	c.setKey(req.Header)
	req.Header.Set("User-Agent", userAgent)

	res, err := c.http.Do(req)
	if err != nil {
		return reply{err: err}
	}
	defer res.Body.Close()
	body, err := io.ReadAll(io.LimitReader(res.Body, maxBody))
	if err != nil {
		if ctx.Err() != nil {
			return reply{err: ctx.Err()}
		}
		body = nil
	}
	return reply{status: res.StatusCode, body: body}
}

// answer turns the API's "data" object into an Info.
func answer(raw json.RawMessage) (Info, bool) {
	var data map[string]any
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	if decoder.Decode(&data) != nil || data == nil {
		return Info{}, false
	}
	geo, _ := data["geoLocation"].(map[string]any)
	zone, _ := data["timezone"].(map[string]any)
	currency, _ := data["currency"].(map[string]any)
	security, _ := data["security"].(map[string]any)
	// current_time is the time of the lookup; kept in a cache it would be wrong.
	delete(zone, "current_time")

	var kept bytes.Buffer
	encoder := json.NewEncoder(&kept)
	encoder.SetEscapeHTML(false)
	if encoder.Encode(data) != nil {
		return Info{}, false
	}

	info := Info{
		CountryCode: text(geo, "countryCode"),
		Country:     text(geo, "country"),
		Currency:    text(currency, "code"),
		Timezone:    text(zone, "time_zone"),
		IsVPN:       flag(security, "isVpn"),
		IsTor:       flag(security, "isTor"),
		Data:        bytes.TrimSpace(kept.Bytes()),
	}
	// With no country the API can still say is_in_eu: true, so it is not trusted.
	if info.CountryCode != "" {
		info.IsEU = flag(geo, "is_in_eu")
	}
	return info, true
}

func text(object map[string]any, key string) string {
	s, _ := object[key].(string)
	return s
}

func flag(object map[string]any, key string) *bool {
	if b, ok := object[key].(bool); ok {
		return &b
	}
	return nil
}
