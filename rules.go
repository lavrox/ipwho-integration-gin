package ipwho

import (
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"strings"
)

// Refusal is the body of the default refusal.
const Refusal = "Sorry, this is not available in your country."

// Countries is a checked block list or allow list.
type Countries struct {
	codes map[string]bool
	allow bool
}

// BlockList checks a list of two-letter country codes to refuse. Spaces and
// letter case don't matter, and empty strings are left out.
func BlockList(codes []string) (Countries, error) {
	return countries("block list", codes, false)
}

// AllowList checks a list of two-letter country codes to let through. An empty
// list is an error.
func AllowList(codes []string) (Countries, error) {
	list, err := countries("allow list", codes, true)
	if err == nil && len(list.codes) == 0 {
		err = errors.New("ipwho: allow list: the list is empty, which would block every country")
	}
	return list, err
}

func countries(name string, codes []string, allow bool) (Countries, error) {
	list := Countries{codes: make(map[string]bool), allow: allow}
	for _, value := range codes {
		code := strings.TrimSpace(value)
		if code == "" {
			continue
		}
		if len(code) != 2 || !isLetter(code[0]) || !isLetter(code[1]) {
			return list, fmt.Errorf("ipwho: %s: %q is not a two-letter country code", name, value)
		}
		code = strings.ToUpper(code)
		switch code {
		case "UK":
			return list, fmt.Errorf(`ipwho: %s: use "GB" for the United Kingdom`, name)
		case "EU":
			return list, fmt.Errorf(`ipwho: %s: "EU" is not a country. List each one, or check Info.IsEU`, name)
		}
		list.codes[code] = true
	}
	return list, nil
}

func isLetter(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z')
}

// Refuses reports whether a visitor from countryCode is refused. An empty code
// means the country is unknown.
func (l Countries) Refuses(countryCode string, blockUnknown bool) bool {
	if countryCode == "" {
		return blockUnknown
	}
	return l.codes[strings.ToUpper(countryCode)] != l.allow
}

type rule struct {
	blockUnknown bool
	status       int
	onBlock      http.Handler
}

// RuleOption changes a country rule.
type RuleOption func(*rule)

// BlockUnknown refuses visitors whose country is unknown. The default is to
// let them through.
func BlockUnknown() RuleOption { return func(r *rule) { r.blockUnknown = true } }

// Status sets the status of a refusal: 400 to 599, default 403.
func Status(code int) RuleOption { return func(r *rule) { r.status = code } }

// OnBlock sends your own response to a refused request. If it writes nothing,
// the default refusal is sent.
func OnBlock(h http.Handler) RuleOption { return func(r *rule) { r.onBlock = h } }

// BlockCountries returns middleware that refuses visitors from the listed
// countries. It goes inside Client.Middleware, which does the lookup.
func BlockCountries(codes []string, options ...RuleOption) (func(http.Handler) http.Handler, error) {
	list, err := BlockList(codes)
	if err != nil {
		return nil, err
	}
	return gate(list, options)
}

// AllowCountries returns middleware that lets through only visitors from the
// listed countries, and, unless BlockUnknown is given, visitors whose country
// is unknown.
func AllowCountries(codes []string, options ...RuleOption) (func(http.Handler) http.Handler, error) {
	list, err := AllowList(codes)
	if err != nil {
		return nil, err
	}
	return gate(list, options)
}

// Must panics if a rule could not be built. Use it at start-up:
//
//	noAQ := ipwho.Must(ipwho.BlockCountries([]string{"AQ"}))
func Must(middleware func(http.Handler) http.Handler, err error) func(http.Handler) http.Handler {
	if err != nil {
		panic(err)
	}
	return middleware
}

func gate(list Countries, options []RuleOption) (func(http.Handler) http.Handler, error) {
	settings := rule{status: http.StatusForbidden}
	for _, option := range options {
		option(&settings)
	}
	if settings.status < 400 || settings.status > 599 {
		return nil, fmt.Errorf("ipwho: Status must be from 400 to 599, not %d (use OnBlock to redirect)", settings.status)
	}
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			info, ok := FromContext(r.Context())
			if !ok {
				log.Print("ipwho: a country rule ran without the lookup, so the request was refused. Wrap your handler in client.Middleware.")
				http.Error(w, http.StatusText(http.StatusInternalServerError), http.StatusInternalServerError)
				return
			}
			if !list.Refuses(info.CountryCode, settings.blockUnknown) {
				next.ServeHTTP(w, r)
				return
			}
			w.Header().Set("Cache-Control", "private, no-store")
			if settings.onBlock != nil {
				sent := &sentWriter{ResponseWriter: w}
				settings.onBlock.ServeHTTP(sent, r)
				if sent.wrote {
					return
				}
			}
			w.Header().Set("Content-Type", "text/plain; charset=utf-8")
			w.WriteHeader(settings.status)
			_, _ = io.WriteString(w, Refusal)
		})
	}, nil
}

// sentWriter notes whether a custom refusal sent anything.
type sentWriter struct {
	http.ResponseWriter
	wrote bool
}

func (s *sentWriter) WriteHeader(status int) {
	if status >= 200 || status == http.StatusSwitchingProtocols {
		s.wrote = true
	}
	s.ResponseWriter.WriteHeader(status)
}

func (s *sentWriter) Write(b []byte) (int, error) {
	s.wrote = true
	return s.ResponseWriter.Write(b)
}

func (s *sentWriter) Flush() {
	s.wrote = true
	_ = http.NewResponseController(s.ResponseWriter).Flush()
}

// Unwrap lets http.ResponseController reach the real writer.
func (s *sentWriter) Unwrap() http.ResponseWriter { return s.ResponseWriter }
