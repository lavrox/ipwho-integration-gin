// A real net/http app, with a stand-in for the API. No key, no network.
package ipwho_test

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	ipwho "github.com/lavrox/ipwho-integration-gin"
)

// A reply captured from GET /ip/91.0.0.1?get=geoLocation,timezone,currency,security
var germany = func() string {
	b, err := os.ReadFile("testdata/reply-91.0.0.1.json")
	if err != nil {
		panic(err)
	}
	return string(b)
}()

type fakeAPI struct {
	mu    sync.Mutex
	calls []*http.Request
	reply func(r *http.Request, n int) (*http.Response, error)
}

func (f *fakeAPI) RoundTrip(r *http.Request) (*http.Response, error) {
	f.mu.Lock()
	f.calls = append(f.calls, r)
	n, reply := len(f.calls), f.reply
	f.mu.Unlock()
	if reply == nil {
		return respond(200, germany)
	}
	return reply(r, n)
}

func (f *fakeAPI) count() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.calls)
}

func respond(status int, body string) (*http.Response, error) {
	return &http.Response{
		StatusCode: status,
		Header:     http.Header{},
		Body:       io.NopCloser(strings.NewReader(body)),
	}, nil
}

func always(status int, body string) func(*http.Request, int) (*http.Response, error) {
	return func(*http.Request, int) (*http.Response, error) { return respond(status, body) }
}

// newClient has one trusted proxy, so a test sets the visitor's address with
// X-Forwarded-For.
func newClient(t *testing.T, api *fakeAPI, change ...func(*ipwho.Config)) *ipwho.Client {
	t.Helper()
	cfg := ipwho.Config{
		APIKey:         "test-key",
		Transport:      api,
		TrustedProxies: 1,
		OnError:        func(*ipwho.LookupError) {},
	}
	for _, c := range change {
		c(&cfg)
	}
	client, err := ipwho.New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	return client
}

var show = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
	info, _ := ipwho.FromContext(r.Context())
	_ = json.NewEncoder(w).Encode(info)
})

var secret = http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
	_, _ = io.WriteString(w, "secret")
})

func get(h http.Handler, forwardedFor, path string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(http.MethodGet, path, nil)
	if forwardedFor != "" {
		r.Header.Set("X-Forwarded-For", forwardedFor)
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w
}

func look(t *testing.T, h http.Handler, forwardedFor string) ipwho.Info {
	t.Helper()
	w := get(h, forwardedFor, "/")
	var info ipwho.Info
	if err := json.Unmarshal(w.Body.Bytes(), &info); err != nil {
		t.Fatalf("status %d: %v: %s", w.Code, err, w.Body)
	}
	return info
}

func isTrue(b *bool) bool  { return b != nil && *b }
func isFalse(b *bool) bool { return b != nil && !*b }

func TestSetsCountryCurrencyTimeZoneAndFlags(t *testing.T) {
	h := newClient(t, &fakeAPI{}).Middleware(show)
	info := look(t, h, "91.0.0.1")
	got := []string{info.IP, info.CountryCode, info.Country, info.Currency, info.Timezone, info.Error}
	want := []string{"91.0.0.1", "DE", "Germany", "EUR", "Europe/Berlin", ""}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("got %q, want %q", got, want)
	}
	if !isTrue(info.IsEU) || !isFalse(info.IsVPN) || !isFalse(info.IsTor) {
		t.Fatalf("flags: %+v", info)
	}
	var data map[string]map[string]any
	if err := json.Unmarshal(info.Data, &data); err != nil {
		t.Fatal(err)
	}
	if data["geoLocation"]["postal_Code"] != "40211" { // the API's own key names
		t.Fatalf("data: %s", info.Data)
	}
	if _, ok := data["timezone"]["current_time"]; ok {
		t.Fatal("current_time was kept")
	}
}

func TestAnAddressWithNoKnownCountryIsNotInTheEU(t *testing.T) {
	// The shape returned for 2606:4700:4700::1111 on 29 December 2026.
	api := &fakeAPI{reply: always(200, `{"success":true,"data":{"currency":null,"geoLocation":{"countryCode":null,"country":null,"is_in_eu":true}}}`)}
	info := look(t, newClient(t, api).Middleware(show), "2606:4700:4700::1111")
	if info.CountryCode != "" || info.IsEU != nil || info.Currency != "" || info.Timezone != "" || info.IsVPN != nil || info.Error != "" {
		t.Fatalf("%+v", info)
	}
}

func TestSendsTheKeyInAHeaderOnly(t *testing.T) {
	api := &fakeAPI{}
	look(t, newClient(t, api).Middleware(show), "91.0.0.1")
	r := api.calls[0]
	if got, want := r.URL.String(), "https://api.ipwho.org/ip/91.0.0.1?get=geoLocation,timezone,currency,security"; got != want {
		t.Fatalf("URL %s", got)
	}
	if r.Header.Get("X-API-Key") != "test-key" || r.Header.Get("User-Agent") != "ipwho-gin/"+ipwho.Version {
		t.Fatalf("headers %v", r.Header)
	}
	if _, ok := r.Context().Deadline(); !ok {
		t.Fatal("no time limit on the request")
	}
}

func TestReadsTheKeyFromTheEnvironment(t *testing.T) {
	t.Setenv("IPWHO_API_KEY", " env-key ")
	api := &fakeAPI{}
	newClient(t, api, func(c *ipwho.Config) { c.APIKey = "" }).Lookup("91.0.0.1")
	if got := api.calls[0].Header.Get("X-API-Key"); got != "env-key" {
		t.Fatalf("key %q", got)
	}
}

func TestARedirectIsNotFollowed(t *testing.T) {
	api := &fakeAPI{reply: func(*http.Request, int) (*http.Response, error) {
		res, _ := respond(302, "")
		res.Header.Set("Location", "https://example.com/")
		return res, nil
	}}
	info := newClient(t, api).Lookup("91.0.0.1")
	if info.Error != "http_302" || api.count() != 1 {
		t.Fatalf("%q after %d calls", info.Error, api.count())
	}
}

func TestOneLookupForRepeatAndSimultaneousRequests(t *testing.T) {
	api := &fakeAPI{reply: func(*http.Request, int) (*http.Response, error) {
		time.Sleep(30 * time.Millisecond)
		return respond(200, germany)
	}}
	h := newClient(t, api).Middleware(show)
	var wg sync.WaitGroup
	for range 5 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if w := get(h, "91.0.0.1", "/"); !strings.Contains(w.Body.String(), `"countryCode":"DE"`) {
				t.Error(w.Body.String())
			}
		}()
	}
	wg.Wait()
	get(h, "91.0.0.1", "/")
	if api.count() != 1 {
		t.Fatalf("%d calls", api.count())
	}
}

func TestLooksAnAddressUpAgainWhenTheCacheTimeIsOver(t *testing.T) {
	api := &fakeAPI{}
	client := newClient(t, api, func(c *ipwho.Config) { c.CacheTTL = time.Millisecond })
	client.Lookup("91.0.0.1")
	time.Sleep(10 * time.Millisecond)
	client.Lookup("91.0.0.1")
	if api.count() != 2 {
		t.Fatalf("%d calls", api.count())
	}
}

func TestKeepsAtMostMaxEntriesAddresses(t *testing.T) {
	api := &fakeAPI{}
	client := newClient(t, api, func(c *ipwho.Config) { c.MaxEntries = 1 })
	for _, ip := range []string{"91.0.0.1", "91.0.0.2", "91.0.0.1"} {
		client.Lookup(ip)
	}
	if api.count() != 3 {
		t.Fatalf("%d calls", api.count())
	}
}

func TestPrivateAndReservedAddressesAreNotSent(t *testing.T) {
	api := &fakeAPI{}
	h := newClient(t, api).Middleware(show)
	for _, ip := range []string{
		"0.1.2.3", "10.0.0.1", "100.64.0.1", "127.0.0.1", "169.254.1.1", "172.16.0.1", "192.168.1.5",
		"192.0.0.1", "192.0.2.1", "198.18.0.1", "198.51.100.7", "203.0.113.9", "224.0.0.1", "240.0.0.1",
		"::", "::1", "fd00::1", "fe80::1%eth0", "ff02::1", "64:ff9b::5b00:1", "2001:db8::1",
		"::ffff:127.0.0.1", "::ffff:a00:1", "garbage", "91.0.0.1:port", "[91.0.0.1", "091.0.0.1", "",
	} {
		if info := look(t, h, ip); info.Error != ipwho.CodeNoPublicIP || info.IP != "" {
			t.Errorf("%q: %+v", ip, info)
		}
	}
	if api.count() != 0 {
		t.Fatalf("%d calls", api.count())
	}
}

func TestCleansPortsBracketsZonesAndIPv4Mapped(t *testing.T) {
	api := &fakeAPI{}
	h := newClient(t, api).Middleware(show)
	cases := [][2]string{
		{"91.0.0.1:5555", "91.0.0.1"},
		{"::ffff:91.0.0.2", "91.0.0.2"},
		{"::ffff:5b00:3", "91.0.0.3"},
		{"::FFFF:5B00:0004", "91.0.0.4"},
		{"0:0:0:0:0:ffff:5b00:5", "91.0.0.5"},
		{"0000:0000:0000:0000:0000:ffff:91.0.0.6", "91.0.0.6"},
		{"[::ffff:91.0.0.7]:443", "91.0.0.7"},
		{"[2a02:8100::1]:443", "2a02:8100::1"},
		{"[2a02:8100:1::1]", "2a02:8100:1::1"},
		{"2a02:8100:2::1%eth0", "2a02:8100:2::1"},
	}
	for _, c := range cases {
		if got := look(t, h, c[0]).IP; got != c[1] {
			t.Errorf("%s: got %q, want %q", c[0], got, c[1])
		}
	}
	if api.count() != len(cases) { // one each: they are different visitors
		t.Fatalf("%d calls", api.count())
	}
}

func TestAVisitorCannotPickTheirAddress(t *testing.T) {
	proxies := func(n int) http.Handler {
		return newClient(t, &fakeAPI{}, func(c *ipwho.Config) { c.TrustedProxies = n }).Middleware(show)
	}
	if got := look(t, proxies(1), "8.8.4.4, 91.0.0.1").IP; got != "91.0.0.1" {
		t.Errorf("one proxy: %q", got)
	}
	if got := look(t, proxies(2), "8.8.4.4, 91.0.0.1, 10.0.0.2").IP; got != "91.0.0.1" {
		t.Errorf("two proxies: %q", got)
	}
	// All header lines count, not only the first.
	r := httptest.NewRequest(http.MethodGet, "/", nil)
	r.Header.Add("X-Forwarded-For", "8.8.4.4")
	r.Header.Add("X-Forwarded-For", "91.0.0.1")
	w := httptest.NewRecorder()
	proxies(1).ServeHTTP(w, r)
	if !strings.Contains(w.Body.String(), `"ip":"91.0.0.1"`) {
		t.Errorf("two lines: %s", w.Body)
	}
	// With no proxy (the default) a forwarded header is ignored.
	r = httptest.NewRequest(http.MethodGet, "/", nil)
	r.RemoteAddr = "91.0.0.2:40000"
	r.Header.Set("X-Forwarded-For", "8.8.4.4")
	r.Header.Set("X-Real-IP", "8.8.4.4")
	w = httptest.NewRecorder()
	proxies(0).ServeHTTP(w, r)
	if !strings.Contains(w.Body.String(), `"ip":"91.0.0.2"`) {
		t.Errorf("no proxy: %s", w.Body)
	}
}

func TestSkipAndClientIP(t *testing.T) {
	api := &fakeAPI{}
	h := newClient(t, api, func(c *ipwho.Config) {
		c.TrustedProxies = 0
		c.ClientIP = func(r *http.Request) string { return r.Header.Get("CF-Connecting-IP") }
		c.Skip = func(r *http.Request) bool { return r.URL.Path == "/healthz" }
	}).Middleware(show)

	if w := get(h, "", "/healthz"); !strings.Contains(w.Body.String(), `"error":"skipped"`) || api.count() != 0 {
		t.Fatalf("skip: %s", w.Body)
	}
	r := httptest.NewRequest(http.MethodGet, "/", nil)
	r.Header.Set("CF-Connecting-IP", "91.0.0.9")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if !strings.Contains(w.Body.String(), `"ip":"91.0.0.9"`) {
		t.Fatalf("ClientIP: %s", w.Body)
	}
}

func TestFailuresNeverFailTheRequestAndSayWhy(t *testing.T) {
	cases := []struct {
		code  string
		reply func(*http.Request, int) (*http.Response, error)
	}{
		{"not_found", always(404, `{"success":false,"message":"Reserved range/Invalid IP address"}`)},
		{"http_404", always(404, `<html>not found</html>`)},
		{"http_404", always(404, `{}`)},
		{"invalid_api_key", always(401, `{"error":"invalid_api_key"}`)},
		{"missing_entitlement", always(403, `{"error":"missing_entitlement"}`)},
		{"rate_limit_exceeded", always(429, `{"error":"rate_limit_exceeded"}`)},
		{"runtime_unavailable", always(503, `{"error":"runtime_unavailable"}`)},
		{"http_500", always(500, `{"success":false,"message":"lookup error"}`)},
		{"bad_response", always(200, `<html>`)},
		{"bad_response", always(200, `[1]`)},
		{"bad_response", always(200, `{"success":true,"data":null}`)},
		{"bad_response", always(200, `{"success":true,"data":"no"}`)},
		{"network_error", func(*http.Request, int) (*http.Response, error) { return nil, errors.New("connection refused") }},
		{"network_error", func(*http.Request, int) (*http.Response, error) { panic("broken transport") }},
	}
	for _, c := range cases {
		reported := make(chan *ipwho.LookupError, 1)
		client := newClient(t, &fakeAPI{reply: c.reply}, func(cfg *ipwho.Config) {
			cfg.OnError = func(e *ipwho.LookupError) { reported <- e }
		})
		w := get(client.Middleware(show), "91.0.0.1", "/")
		var info ipwho.Info
		if err := json.Unmarshal(w.Body.Bytes(), &info); err != nil || w.Code != 200 {
			t.Fatalf("%s: status %d, %v", c.code, w.Code, err)
		}
		if info.Error != c.code || info.CountryCode != "" || string(info.Data) != "null" {
			t.Errorf("%s: %+v", c.code, info)
		}
		if c.code == "not_found" { // an answer, not a failure
			continue
		}
		select {
		case e := <-reported:
			if e.Code != c.code {
				t.Errorf("%s: reported %s", c.code, e.Code)
			}
		case <-time.After(time.Second):
			t.Errorf("%s: not reported", c.code)
		}
	}
}

func TestASlowAPIIsGivenUpOn(t *testing.T) {
	polite := func(r *http.Request, _ int) (*http.Response, error) {
		select {
		case <-r.Context().Done():
			return nil, r.Context().Err()
		case <-time.After(2 * time.Second):
			return respond(200, germany)
		}
	}
	release := make(chan struct{})
	defer close(release)
	deaf := func(*http.Request, int) (*http.Response, error) {
		<-release // ignores the context
		return respond(200, germany)
	}
	for name, reply := range map[string]func(*http.Request, int) (*http.Response, error){"polite": polite, "deaf": deaf} {
		client := newClient(t, &fakeAPI{reply: reply}, func(c *ipwho.Config) { c.Timeout = 20 * time.Millisecond })
		start := time.Now()
		if info := client.Lookup("91.0.0.1"); info.Error != ipwho.CodeTimeout || time.Since(start) > time.Second {
			t.Errorf("%s: %q after %v", name, info.Error, time.Since(start))
		}
	}
}

func TestAtMostAHundredLookupsRunAtOnce(t *testing.T) {
	release := make(chan struct{})
	defer close(release)
	api := &fakeAPI{reply: func(*http.Request, int) (*http.Response, error) {
		<-release
		return respond(200, germany)
	}}
	client := newClient(t, api, func(c *ipwho.Config) { c.Timeout = 200 * time.Millisecond })
	var wg sync.WaitGroup
	for i := range 150 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if info := client.Lookup(fmt.Sprintf("91.0.1.%d", i+1)); info.Error != ipwho.CodeTimeout {
				t.Error(info.Error)
			}
		}()
	}
	wg.Wait()
	if api.count() > 100 {
		t.Fatalf("%d calls at once", api.count())
	}
}

func TestAfterARefusalItStopsCallingForAWhile(t *testing.T) {
	for _, status := range []int{401, 403, 429} {
		api := &fakeAPI{reply: always(status, `{"error":"rate_limit_exceeded"}`)}
		client := newClient(t, api)
		client.Lookup("91.0.0.1")
		if info := client.Lookup("91.0.0.2"); info.Error != "rate_limit_exceeded" || info.IP != "91.0.0.2" || api.count() != 1 {
			t.Errorf("%d: %+v after %d calls", status, info, api.count())
		}
	}
}

func TestAfterABurstLimitItCallsAgainAboutASecondLater(t *testing.T) {
	api := &fakeAPI{reply: func(_ *http.Request, n int) (*http.Response, error) {
		if n == 1 {
			return respond(429, `{"error":"burst_limit_exceeded"}`)
		}
		return respond(200, germany)
	}}
	client := newClient(t, api)
	client.Lookup("91.0.0.1")
	time.Sleep(1100 * time.Millisecond)
	if info := client.Lookup("91.0.0.1"); info.CountryCode != "DE" {
		t.Fatalf("%+v", info)
	}
}

func TestALateBurstRefusalDoesNotCutALongerPause(t *testing.T) {
	api := &fakeAPI{reply: func(r *http.Request, _ int) (*http.Response, error) {
		if strings.HasSuffix(r.URL.Path, "91.0.0.2") {
			time.Sleep(60 * time.Millisecond)
			return respond(429, `{"error":"burst_limit_exceeded"}`)
		}
		time.Sleep(5 * time.Millisecond)
		return respond(429, `{"error":"rate_limit_exceeded"}`)
	}}
	client := newClient(t, api)
	var wg sync.WaitGroup
	for _, ip := range []string{"91.0.0.1", "91.0.0.2"} {
		wg.Add(1)
		go func() {
			defer wg.Done()
			client.Lookup(ip)
		}()
	}
	wg.Wait()
	time.Sleep(1100 * time.Millisecond)
	if info := client.Lookup("91.0.0.3"); info.Error != "rate_limit_exceeded" || api.count() != 2 {
		t.Fatalf("%q after %d calls", info.Error, api.count())
	}
}

func TestNothingReportedOrPrintedContainsTheKey(t *testing.T) {
	const key = "secret-key-123"
	reported := make(chan *ipwho.LookupError, 1)
	api := &fakeAPI{reply: func(*http.Request, int) (*http.Response, error) {
		return nil, errors.New("bad header: " + key)
	}}
	client := newClient(t, api, func(c *ipwho.Config) {
		c.APIKey = key
		c.OnError = func(e *ipwho.LookupError) { reported <- e }
	})
	client.Lookup("91.0.0.1")
	e := <-reported
	printed := fmt.Sprintf("%v %+v %#v %v %+v %#v %s", e, e, e, client, client, client, e.Error())
	if strings.Contains(printed, key) || errors.Unwrap(e) != nil {
		t.Fatal("the key can be read from a log")
	}
}

func TestAPanickingOnErrorDoesNotFailTheRequest(t *testing.T) {
	called := make(chan struct{}, 1)
	client := newClient(t, &fakeAPI{reply: always(500, `{}`)}, func(c *ipwho.Config) {
		c.OnError = func(*ipwho.LookupError) {
			called <- struct{}{}
			panic("logger down")
		}
	})
	if w := get(client.Middleware(show), "91.0.0.1", "/"); w.Code != 200 {
		t.Fatal(w.Code)
	}
	<-called
	// The warning is made on the request's own goroutine.
	if w := get(client.Middleware(show), "10.0.0.1", "/"); w.Code != 200 {
		t.Fatal(w.Code)
	}
	<-called
	time.Sleep(20 * time.Millisecond) // a panic that got out would end the test run here
}

func TestAKnownCountryIsKeptWhenALaterLookupFails(t *testing.T) {
	for _, status := range []int{500, 429} {
		api := &fakeAPI{reply: func(_ *http.Request, n int) (*http.Response, error) {
			if n == 1 {
				return respond(200, germany)
			}
			return respond(status, `{"error":"rate_limit_exceeded"}`)
		}}
		client := newClient(t, api, func(c *ipwho.Config) { c.CacheTTL = time.Millisecond })
		h := client.Middleware(ipwho.Must(ipwho.BlockCountries([]string{"DE"}))(secret))
		for i := range 3 {
			if w := get(h, "91.0.0.1", "/"); w.Code != 403 {
				t.Errorf("%d, request %d: %d", status, i+1, w.Code)
			}
			time.Sleep(10 * time.Millisecond)
		}
	}
}

func TestIPv6AddressesInOneBlockShareALookup(t *testing.T) {
	api := &fakeAPI{}
	h := newClient(t, api).Middleware(show)
	if got := look(t, h, "2a02:8100:1:2::1").IP; got != "2a02:8100:1:2::1" {
		t.Fatal(got)
	}
	second := look(t, h, "2a02:8100:0001:0002:ffff:ffff:ffff:ffff")
	if second.IP != "2a02:8100:1:2:ffff:ffff:ffff:ffff" || second.CountryCode != "DE" || api.count() != 1 {
		t.Fatalf("%+v after %d calls", second, api.count())
	}
	look(t, h, "2a02:8100:1:3::1")
	look(t, h, "2a02:8100::1")
	if api.count() != 3 {
		t.Fatalf("%d calls", api.count())
	}
}

func TestChangingWhatARequestGotDoesNotChangeTheCache(t *testing.T) {
	client := newClient(t, &fakeAPI{})
	first := client.Lookup("91.0.0.1")
	*first.IsEU = false
	first.Data[0] = 'x'
	if second := client.Lookup("91.0.0.1"); !isTrue(second.IsEU) || second.Data[0] != '{' {
		t.Fatalf("%+v", second)
	}
}

func TestWarnsOnceWhenAForwardedRequestHasNoPublicAddress(t *testing.T) {
	var seen []string
	h := newClient(t, &fakeAPI{}, func(c *ipwho.Config) {
		c.OnError = func(e *ipwho.LookupError) { seen = append(seen, e.Error()) }
	}).Middleware(show)
	look(t, h, "") // local development: nothing forwarded, nothing to say
	if len(seen) != 0 {
		t.Fatal(seen)
	}
	look(t, h, "10.0.0.1")
	look(t, h, "10.0.0.2")
	if len(seen) != 1 || !strings.Contains(seen[0], "proxy") {
		t.Fatal(seen)
	}
}

func TestBlockCountries(t *testing.T) {
	sorry := http.RedirectHandler("/sorry", http.StatusFound)
	silent := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.Header().Set("X-Seen", "1") })
	broken := http.HandlerFunc(func(http.ResponseWriter, *http.Request) { panic("view missing") })
	block := func(codes string, options ...ipwho.RuleOption) http.Handler {
		rule := ipwho.Must(ipwho.BlockCountries(strings.Split(codes, ","), options...))
		return newClient(t, &fakeAPI{}).Middleware(rule(secret))
	}

	w := get(block("de"), "91.0.0.1", "/")
	if w.Code != 403 || w.Header().Get("Cache-Control") != "private, no-store" || w.Body.String() != ipwho.Refusal {
		t.Errorf("default: %d %v %s", w.Code, w.Header(), w.Body)
	}
	if w := get(block("DE", ipwho.Status(451)), "91.0.0.1", "/"); w.Code != 451 {
		t.Errorf("status: %d", w.Code)
	}
	if w := get(block(" fr ,"), "91.0.0.1", "/"); w.Code != 200 || w.Body.String() != "secret" {
		t.Errorf("another country: %d %s", w.Code, w.Body)
	}
	if w := get(block("DE", ipwho.OnBlock(sorry)), "91.0.0.1", "/"); w.Code != 302 || w.Header().Get("Cache-Control") != "private, no-store" {
		t.Errorf("own response: %d %v", w.Code, w.Header())
	}
	// A hook that sends nothing gets the default refusal, not an empty 200.
	if w := get(block("DE", ipwho.OnBlock(silent)), "91.0.0.1", "/"); w.Code != 403 || w.Body.String() != ipwho.Refusal {
		t.Errorf("silent hook: %d %s", w.Code, w.Body)
	}

	// A hook that panics must not let the visitor through.
	server := httptest.NewUnstartedServer(block("DE", ipwho.OnBlock(broken)))
	server.Config.ErrorLog = quietLog()
	server.Start()
	defer server.Close()
	req, _ := http.NewRequest(http.MethodGet, server.URL, nil)
	req.Header.Set("X-Forwarded-For", "91.0.0.1")
	if res, err := http.DefaultClient.Do(req); err == nil {
		body, _ := io.ReadAll(res.Body)
		res.Body.Close()
		if res.StatusCode < 400 || strings.Contains(string(body), "secret") {
			t.Errorf("broken hook: %d %s", res.StatusCode, body)
		}
	}
}

func TestAllowCountries(t *testing.T) {
	allow := func(codes ...string) http.Handler {
		return newClient(t, &fakeAPI{}).Middleware(ipwho.Must(ipwho.AllowCountries(codes))(secret))
	}
	if w := get(allow("DE", "FR"), "91.0.0.1", "/"); w.Code != 200 {
		t.Error(w.Code)
	}
	if w := get(allow("AU"), "91.0.0.1", "/"); w.Code != 403 {
		t.Error(w.Code)
	}
}

func TestAnUnknownCountryIsLetThroughUnlessBlockUnknown(t *testing.T) {
	client := newClient(t, &fakeAPI{reply: always(500, `{}`)})
	lenient := client.Middleware(ipwho.Must(ipwho.AllowCountries([]string{"AU"}))(
		ipwho.Must(ipwho.BlockCountries([]string{"DE"}))(secret)))
	strict := client.Middleware(ipwho.Must(ipwho.BlockCountries([]string{"DE"}, ipwho.BlockUnknown()))(secret))
	if w := get(lenient, "91.0.0.1", "/"); w.Code != 200 {
		t.Error(w.Code)
	}
	if w := get(strict, "91.0.0.1", "/"); w.Code != 403 {
		t.Error(w.Code)
	}
}

func TestARuleWithoutTheLookupFailsLoudly(t *testing.T) {
	h := ipwho.Must(ipwho.BlockCountries([]string{"AQ"}))(secret)
	if w := get(h, "91.0.0.1", "/"); w.Code != 500 || strings.Contains(w.Body.String(), "secret") {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
}

func TestARuleRefusesAWebSocketUpgradeBeforeTheHandler(t *testing.T) {
	ran := false
	socket := http.HandlerFunc(func(http.ResponseWriter, *http.Request) { ran = true })
	h := newClient(t, &fakeAPI{}).Middleware(ipwho.Must(ipwho.BlockCountries([]string{"DE"}))(socket))
	r := httptest.NewRequest(http.MethodGet, "/ws", nil)
	r.Header.Set("Connection", "Upgrade")
	r.Header.Set("Upgrade", "websocket")
	r.Header.Set("X-Forwarded-For", "91.0.0.1")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if w.Code != 403 || ran {
		t.Fatal(w.Code, ran)
	}
}

// A rule wrapped around a handler holds however the path to it is spelled.
func TestARouteRuleHoldsForEverySpellingOfThePath(t *testing.T) {
	serve := func(code string) *httptest.Server {
		mux := http.NewServeMux()
		mux.Handle("/shop/", ipwho.Must(ipwho.BlockCountries([]string{code}))(secret))
		mux.HandleFunc("/{$}", func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, "home") })
		return httptest.NewServer(newClient(t, &fakeAPI{}).Middleware(mux))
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
	if got := body(open.URL, "/shop/"); got != "secret" {
		t.Fatal(got)
	}
	for _, path := range []string{
		"/shop", "/shop/", "/shop/items", "/shop/?a=1", "//shop/items", "/./shop/", "/x/../shop/",
		"/%73hop/", "/shop%2Fitems", "/SHOP/", "/shop;x",
	} {
		if got := body(blocked.URL, path); strings.Contains(got, "secret") {
			t.Errorf("%s was let through", path)
		}
	}
}

func TestSetupMistakesFailAtStart(t *testing.T) {
	t.Setenv("IPWHO_API_KEY", "")
	for name, cfg := range map[string]ipwho.Config{
		"no key":              {},
		"blank key":           {APIKey: "  "},
		"key with a break":    {APIKey: "a\nb"},
		"negative Timeout":    {APIKey: "k", Timeout: -time.Second},
		"Timeout in no unit":  {APIKey: "k", Timeout: 1500},
		"CacheTTL in no unit": {APIKey: "k", CacheTTL: 86400},
		"negative entries":    {APIKey: "k", MaxEntries: -1},
		"negative proxies":    {APIKey: "k", TrustedProxies: -1},
		"both address ways":   {APIKey: "k", TrustedProxies: 1, ClientIP: func(*http.Request) string { return "" }},
	} {
		if _, err := ipwho.New(cfg); err == nil {
			t.Errorf("%s: no error", name)
		}
	}
	if _, err := ipwho.New(ipwho.Config{}); err == nil || !strings.Contains(err.Error(), "IPWHO_API_KEY") {
		t.Error(err)
	}
	for name, codes := range map[string][]string{
		"a name": {"Germany"}, "UK": {"uk"}, "EU": {"EU"}, "a digit": {"D1"}, "not ASCII": {"ß"},
	} {
		if _, err := ipwho.BlockCountries(codes); err == nil {
			t.Errorf("%s: no error", name)
		}
	}
	if _, err := ipwho.BlockCountries([]string{"UK"}); err == nil || !strings.Contains(err.Error(), "GB") {
		t.Error(err)
	}
	if _, err := ipwho.AllowCountries([]string{" "}); err == nil || !strings.Contains(err.Error(), "empty") {
		t.Error(err)
	}
	for _, status := range []int{0, 200, 302, 600} {
		if _, err := ipwho.BlockCountries([]string{"DE"}, ipwho.Status(status)); err == nil {
			t.Errorf("status %d: no error", status)
		}
	}
	// An empty value from the environment blocks nothing.
	if _, err := ipwho.BlockCountries(strings.Split("", ",")); err != nil {
		t.Error(err)
	}
}

func quietLog() *log.Logger { return log.New(io.Discard, "", 0) }
