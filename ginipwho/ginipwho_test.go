// A real Gin app, with a stand-in for the API. No key, no network.
package ginipwho_test

import (
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/gin-gonic/gin"
	ipwho "github.com/lavrox/ipwho-integration-gin"
	"github.com/lavrox/ipwho-integration-gin/ginipwho"
)

func TestMain(m *testing.M) {
	gin.SetMode(gin.TestMode)
	os.Exit(m.Run())
}

type fakeAPI struct {
	mu     sync.Mutex
	calls  []string
	status int    // default 200
	body   string // default: the captured reply for 91.0.0.1
}

func (f *fakeAPI) RoundTrip(r *http.Request) (*http.Response, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, r.URL.Path)
	status, body := f.status, f.body
	if status == 0 {
		status = 200
	}
	if body == "" {
		reply, err := os.ReadFile("../testdata/reply-91.0.0.1.json")
		if err != nil {
			return nil, err
		}
		body = string(reply)
	}
	return &http.Response{StatusCode: status, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(body))}, nil
}

// errorCodes collects what reaches OnError.
type errorCodes struct {
	mu    sync.Mutex
	codes []string
}

func (e *errorCodes) add(err *ipwho.LookupError) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.codes = append(e.codes, err.Code)
}

func (e *errorCodes) String() string {
	e.mu.Lock()
	defer e.mu.Unlock()
	return strings.Join(e.codes, " ")
}

// newApp is gin.New() with the lookup added, as a user would set it up.
func newApp(t *testing.T, change ...func(*gin.Engine, *ginipwho.Config)) *gin.Engine {
	t.Helper()
	r := gin.New()
	cfg := ginipwho.Config{APIKey: "test-key", Transport: &fakeAPI{}, OnError: func(*ipwho.LookupError) {}}
	for _, c := range change {
		c(r, &cfg)
	}
	lookup, err := ginipwho.New(r, cfg)
	if err != nil {
		t.Fatal(err)
	}
	r.Use(lookup)
	return r
}

func trust(proxies ...string) func(*gin.Engine, *ginipwho.Config) {
	return func(r *gin.Engine, _ *ginipwho.Config) {
		if err := r.SetTrustedProxies(proxies); err != nil {
			panic(err)
		}
	}
}

func using(api *fakeAPI) func(*gin.Engine, *ginipwho.Config) {
	return func(_ *gin.Engine, c *ginipwho.Config) { c.Transport = api }
}

func show(c *gin.Context) {
	info, _ := ginipwho.Get(c)
	c.JSON(http.StatusOK, info)
}

func secret(c *gin.Context) { c.String(http.StatusOK, "secret") }

// request sends one request from peer with the given headers.
func request(h http.Handler, method, path, peer string, headers ...string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, path, nil)
	if peer != "" {
		r.RemoteAddr = peer
	}
	for i := 0; i+1 < len(headers); i += 2 {
		r.Header.Add(headers[i], headers[i+1])
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w
}

// german is a request from a German visitor, with no proxy.
func german(h http.Handler, path string) *httptest.ResponseRecorder {
	return request(h, http.MethodGet, path, "91.0.0.1:40000")
}

func look(t *testing.T, r *gin.Engine, peer string, headers ...string) ipwho.Info {
	t.Helper()
	w := request(r, http.MethodGet, "/", peer, headers...)
	var info ipwho.Info
	if err := json.Unmarshal(w.Body.Bytes(), &info); err != nil {
		t.Fatalf("status %d: %v: %s", w.Code, err, w.Body)
	}
	return info
}

func TestSetsWhatIsKnownAboutTheVisitor(t *testing.T) {
	api := &fakeAPI{}
	r := newApp(t, using(api), trust())
	r.GET("/", show)
	for range 2 {
		info := look(t, r, "91.0.0.1:40000")
		if info.IP != "91.0.0.1" || info.CountryCode != "DE" || info.Currency != "EUR" || info.Timezone != "Europe/Berlin" || info.Error != "" {
			t.Fatalf("%+v", info)
		}
		if info.IsEU == nil || !*info.IsEU || info.IsVPN == nil || *info.IsVPN || !strings.Contains(string(info.Data), `"postal_Code":"40211"`) {
			t.Fatalf("%+v %s", info, info.Data)
		}
	}
	if len(api.calls) != 1 {
		t.Fatalf("%d calls", len(api.calls))
	}
}

// gin.New() and gin.Default() trust every proxy until told otherwise.
func TestGinsDefaultDoesNotLetAVisitorPickTheirAddress(t *testing.T) {
	seen := &errorCodes{}
	r := newApp(t, func(_ *gin.Engine, c *ginipwho.Config) { c.OnError = seen.add })
	r.GET("/", show)
	for _, c := range []struct{ peer, header, value, want string }{
		{"91.0.0.2:40000", "X-Forwarded-For", "8.8.4.4", "91.0.0.2"},
		{"91.0.0.2:40000", "X-Forwarded-For", "8.8.4.4, 91.0.0.1", "91.0.0.2"},
		{"91.0.0.2:40000", "X-Real-IP", "8.8.4.4", "91.0.0.2"},
		{"[2a02:8100::1]:40000", "X-Forwarded-For", "8.8.4.4", "2a02:8100::1"},
	} {
		if info := look(t, r, c.peer, c.header, c.value); info.IP != c.want {
			t.Errorf("%s: %s from %s gave %q", c.header, c.value, c.peer, info.IP)
		}
	}
	if seen.String() != "gin_trusts_all_proxies" { // once
		t.Errorf("reported %q", seen)
	}
	// Behind a proxy that was never declared, the country is unknown, not forged.
	if info := look(t, r, "10.0.0.5:40000", "X-Forwarded-For", "91.0.0.1"); info.Error != ipwho.CodeNoPublicIP {
		t.Errorf("%+v", info)
	}
}

func TestGinsDefaultWithOtherHeaderNames(t *testing.T) {
	r := newApp(t, func(r *gin.Engine, _ *ginipwho.Config) { r.RemoteIPHeaders = []string{"X-Client-IP"} })
	r.GET("/", show)
	if info := look(t, r, "91.0.0.2:40000", "X-Client-IP", "8.8.4.4"); info.IP != "91.0.0.2" {
		t.Fatalf("%+v", info)
	}
}

func TestGinsTrustedProxiesAreUsed(t *testing.T) {
	seen := &errorCodes{}
	r := newApp(t, trust("10.0.0.0/8"), func(_ *gin.Engine, c *ginipwho.Config) { c.OnError = seen.add })
	r.GET("/", show)
	// The proxy appends the address it saw; what the visitor wrote is on the left.
	if info := look(t, r, "10.0.0.5:40000", "X-Forwarded-For", "8.8.4.4, 91.0.0.1"); info.IP != "91.0.0.1" {
		t.Errorf("behind the proxy: %+v", info)
	}
	if info := look(t, r, "91.0.0.2:40000", "X-Forwarded-For", "8.8.4.4"); info.IP != "91.0.0.2" {
		t.Errorf("past the proxy: %+v", info)
	}
	if seen.String() != "" {
		t.Errorf("reported %q", seen)
	}
}

func TestNoTrustedProxiesMeansTheConnectionsAddress(t *testing.T) {
	r := newApp(t, trust())
	r.GET("/", show)
	if info := look(t, r, "91.0.0.2:40000", "X-Forwarded-For", "8.8.4.4"); info.IP != "91.0.0.2" {
		t.Fatalf("%+v", info)
	}
}

func TestGinsTrustedPlatformIsUsed(t *testing.T) {
	r := newApp(t, func(r *gin.Engine, _ *ginipwho.Config) { r.TrustedPlatform = gin.PlatformCloudflare })
	r.GET("/", show)
	if info := look(t, r, "91.0.0.2:40000", "CF-Connecting-IP", "91.0.0.1"); info.IP != "91.0.0.1" {
		t.Errorf("platform header: %+v", info)
	}
	if info := look(t, r, "91.0.0.2:40000", "X-Forwarded-For", "8.8.4.4"); info.IP != "91.0.0.2" {
		t.Errorf("without it: %+v", info)
	}
}

// overUnix sends a request through a real unix socket, as nginx would.
func overUnix(t *testing.T, r *gin.Engine, headers ...string) ipwho.Info {
	t.Helper()
	socket := filepath.Join(t.TempDir(), "s")
	listener, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	server := &http.Server{Handler: r}
	go func() { _ = server.Serve(listener) }()
	defer server.Close()
	client := &http.Client{Transport: &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, "unix", socket)
		},
	}}
	req, err := http.NewRequest(http.MethodGet, "http://app/", nil)
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i+1 < len(headers); i += 2 {
		req.Header.Add(headers[i], headers[i+1])
	}
	res, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	var info ipwho.Info
	if err := json.NewDecoder(res.Body).Decode(&info); err != nil {
		t.Fatalf("status %d: %v", res.StatusCode, err)
	}
	return info
}

// Gin trusts whoever connects to a unix socket, and by default every address in
// the chain too, so it would take what the visitor wrote on the left.
func TestAUnixSocketDoesNotLetAVisitorPickTheirAddress(t *testing.T) {
	seen := &errorCodes{}
	r := newApp(t, func(_ *gin.Engine, c *ginipwho.Config) { c.OnError = seen.add })
	r.GET("/", show)
	for _, headers := range [][]string{
		{"X-Forwarded-For", "8.8.4.4, 91.0.0.1"},
		{"X-Forwarded-For", "8.8.4.4"},
		{"X-Real-IP", "8.8.4.4"},
		nil,
	} {
		if info := overUnix(t, r, headers...); info.IP != "" || info.Error != ipwho.CodeNoPublicIP {
			t.Errorf("%v: %+v", headers, info)
		}
	}
	if seen.String() != "gin_trusts_all_proxies no_public_ip" {
		t.Errorf("reported %q", seen)
	}
}

func TestBehindAProxyOnAUnixSocket(t *testing.T) {
	seen := &errorCodes{}
	r := newApp(t, trust(), func(_ *gin.Engine, c *ginipwho.Config) { c.OnError = seen.add })
	r.GET("/", show)
	if info := overUnix(t, r, "X-Forwarded-For", "8.8.4.4, 91.0.0.1"); info.IP != "91.0.0.1" {
		t.Errorf("%+v", info)
	}
	if seen.String() != "" {
		t.Errorf("reported %q", seen)
	}
}

// FullPath is empty when no route matches, so a skip by path reads the URL.
func TestSkipByPathCoversAPathWithNoRoute(t *testing.T) {
	api := &fakeAPI{}
	var fullPath []string
	r := newApp(t, using(api), trust(), func(_ *gin.Engine, c *ginipwho.Config) {
		c.Skip = func(c *gin.Context) bool {
			fullPath = append(fullPath, c.FullPath())
			return c.Request.URL.Path == "/favicon.ico"
		}
	})
	if w := german(r, "/favicon.ico"); w.Code != 404 || len(api.calls) != 0 {
		t.Fatal(w.Code, api.calls)
	}
	if german(r, "/nothing-here"); len(api.calls) != 1 {
		t.Fatal(api.calls)
	}
	if strings.Join(fullPath, "") != "" {
		t.Fatalf("FullPath was %q", fullPath)
	}
}

func TestSkipAndClientIP(t *testing.T) {
	api := &fakeAPI{}
	r := newApp(t, using(api), func(_ *gin.Engine, c *ginipwho.Config) {
		c.ClientIP = func(c *gin.Context) string { return c.GetHeader("X-Visitor") }
		c.Skip = func(c *gin.Context) bool { return c.FullPath() == "/healthz" }
	})
	r.GET("/", show)
	r.GET("/healthz", show)
	if w := german(r, "/healthz"); !strings.Contains(w.Body.String(), `"error":"skipped"`) || len(api.calls) != 0 {
		t.Fatalf("skip: %s", w.Body)
	}
	if info := look(t, r, "", "X-Visitor", "91.0.0.9"); info.IP != "91.0.0.9" {
		t.Fatalf("%+v", info)
	}
}

func TestAFailedLookupNeverFailsTheRequest(t *testing.T) {
	r := newApp(t, using(&fakeAPI{status: 500, body: `{}`}), trust(), func(_ *gin.Engine, c *ginipwho.Config) {
		c.OnError = func(*ipwho.LookupError) { panic("logger down") }
	})
	r.GET("/", show)
	w := german(r, "/")
	if w.Code != 200 || !strings.Contains(w.Body.String(), `"error":"http_500"`) {
		t.Fatal(w.Code, w.Body)
	}
}

// guarded serves "secret" at /shop, behind the rule.
func guarded(t *testing.T, rule gin.HandlerFunc) *gin.Engine {
	t.Helper()
	r := newApp(t, trust())
	r.Use(gin.RecoveryWithWriter(io.Discard))
	shop := r.Group("/shop", rule)
	shop.GET("", secret)
	shop.GET("/items", secret)
	shop.POST("", secret)
	r.GET("/", func(c *gin.Context) { c.String(http.StatusOK, "home") })
	return r
}

func TestBlockCountries(t *testing.T) {
	block := func(codes string, options ...ginipwho.RuleOption) *gin.Engine {
		return guarded(t, ginipwho.Must(ginipwho.BlockCountries(strings.Split(codes, ","), options...)))
	}
	w := german(block("de"), "/shop")
	if w.Code != 403 || w.Header().Get("Cache-Control") != "private, no-store" || w.Body.String() != ipwho.Refusal {
		t.Errorf("default: %d %v %s", w.Code, w.Header(), w.Body)
	}
	if w := german(block("de"), "/"); w.Code != 200 {
		t.Errorf("outside the group: %d", w.Code)
	}
	if w := german(block("FR"), "/shop"); w.Code != 200 || w.Body.String() != "secret" {
		t.Errorf("another country: %d %s", w.Code, w.Body)
	}
	if w := german(block("DE", ginipwho.Status(451)), "/shop"); w.Code != 451 {
		t.Errorf("status: %d", w.Code)
	}
}

func TestOnBlock(t *testing.T) {
	cases := map[string]struct {
		hook   gin.HandlerFunc
		method string
		status int
		body   string // "" means: anything but the protected page
	}{
		"redirect":         {func(c *gin.Context) { c.Redirect(302, "/") }, "GET", 302, ""},
		"redirect on POST": {func(c *gin.Context) { c.Redirect(303, "/") }, "POST", 303, ""},
		"own status":       {func(c *gin.Context) { c.Status(451) }, "GET", 451, ""},
		"own page":         {func(c *gin.Context) { c.String(403, "not here") }, "GET", 403, "not here"},
		"sends nothing":    {func(*gin.Context) {}, "GET", 403, ipwho.Refusal},
		"calls Next":       {func(c *gin.Context) { c.Next() }, "GET", 403, ipwho.Refusal},
		"panics":           {func(*gin.Context) { panic("view missing") }, "GET", 500, ""},
	}
	for name, c := range cases {
		r := guarded(t, ginipwho.Must(ginipwho.BlockCountries([]string{"DE"}, ginipwho.OnBlock(c.hook))))
		w := request(r, c.method, "/shop", "91.0.0.1:40000")
		if w.Code != c.status || strings.Contains(w.Body.String(), "secret") || (c.body != "" && w.Body.String() != c.body) {
			t.Errorf("%s: %d %q", name, w.Code, w.Body)
		}
	}
}

func TestAllowCountriesAndAnUnknownCountry(t *testing.T) {
	allow := func(code string) *gin.Engine {
		return guarded(t, ginipwho.Must(ginipwho.AllowCountries([]string{code})))
	}
	if w := german(allow("DE"), "/shop"); w.Code != 200 {
		t.Error(w.Code)
	}
	if w := german(allow("AU"), "/shop"); w.Code != 403 {
		t.Error(w.Code)
	}
	// A private address: the country is unknown.
	if w := request(allow("AU"), "GET", "/shop", "10.0.0.1:1"); w.Code != 200 {
		t.Error(w.Code)
	}
	strict := guarded(t, ginipwho.Must(ginipwho.BlockCountries([]string{"AU"}, ginipwho.BlockUnknown())))
	if w := request(strict, "GET", "/shop", "10.0.0.1:1"); w.Code != 403 {
		t.Error(w.Code)
	}
}

func TestAnAppWideRuleCoversUnknownRoutesToo(t *testing.T) {
	r := newApp(t, trust())
	r.Use(ginipwho.Must(ginipwho.BlockCountries([]string{"DE"})))
	r.GET("/", secret)
	for _, path := range []string{"/", "/no-such-page"} {
		if w := german(r, path); w.Code != 403 || w.Body.String() != ipwho.Refusal {
			t.Errorf("%s: %d %s", path, w.Code, w.Body)
		}
	}
}

func TestARuleWithoutTheLookupFailsLoudly(t *testing.T) {
	r := gin.New()
	r.GET("/", ginipwho.Must(ginipwho.BlockCountries([]string{"AQ"})), secret)
	if w := german(r, "/"); w.Code != 500 || strings.Contains(w.Body.String(), "secret") {
		t.Fatal(w.Code, w.Body)
	}
}

func TestARuleRefusesAWebSocketUpgradeBeforeTheHandler(t *testing.T) {
	ran := false
	r := newApp(t, trust())
	r.GET("/ws", ginipwho.Must(ginipwho.BlockCountries([]string{"DE"})), func(*gin.Context) { ran = true })
	w := request(r, "GET", "/ws", "91.0.0.1:40000", "Connection", "Upgrade", "Upgrade", "websocket")
	if w.Code != 403 || ran {
		t.Fatal(w.Code, ran)
	}
}

// A rule on a group holds however the path to it is spelled.
func TestAGroupRuleHoldsForEverySpellingOfThePath(t *testing.T) {
	serve := func(code string) *httptest.Server {
		r := guarded(t, ginipwho.Must(ginipwho.BlockCountries([]string{code})))
		// Every test request comes from this machine, which stands for the proxy.
		if err := r.SetTrustedProxies([]string{"127.0.0.1"}); err != nil {
			t.Fatal(err)
		}
		return httptest.NewServer(r)
	}
	blocked, open := serve("DE"), serve("FR")
	defer blocked.Close()
	defer open.Close()
	body := func(base, path string) string {
		req, err := http.NewRequest(http.MethodGet, base+path, nil)
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("X-Forwarded-For", "91.0.0.1")
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		b, _ := io.ReadAll(res.Body)
		return string(b)
	}
	if got := body(open.URL, "/shop/items"); got != "secret" {
		t.Fatal(got)
	}
	for _, path := range []string{
		"/shop", "/shop/", "/shop/items", "/shop/items/", "//shop/items", "/./shop", "/x/../shop",
		"/%73hop/items", "/shop%2Fitems", "/SHOP", "/shop?a=1",
	} {
		if got := body(blocked.URL, path); strings.Contains(got, "secret") {
			t.Errorf("%s was let through", path)
		}
	}
}

func TestSetupMistakesFailAtStart(t *testing.T) {
	t.Setenv("IPWHO_API_KEY", "")
	if _, err := ginipwho.New(gin.New(), ginipwho.Config{}); err == nil || !strings.Contains(err.Error(), "IPWHO_API_KEY") {
		t.Error(err)
	}
	if _, err := ginipwho.New(nil, ginipwho.Config{APIKey: "k"}); err == nil {
		t.Error("no engine: no error")
	}
	if _, err := ginipwho.BlockCountries([]string{"UK"}); err == nil {
		t.Error("UK: no error")
	}
	if _, err := ginipwho.AllowCountries(nil); err == nil {
		t.Error("empty allow list: no error")
	}
	if _, err := ginipwho.BlockCountries([]string{"DE"}, ginipwho.Status(200)); err == nil {
		t.Error("status 200: no error")
	}
}
