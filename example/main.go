// A net/http server with the middleware. From the repository root:
//
//	IPWHO_API_KEY=your-key TRUSTED_PROXIES=1 go run ./example
//	curl -H 'X-Forwarded-For: 91.0.0.1' http://localhost:3000/
//
// TRUSTED_PROXIES=1 lets the header above stand in for a visitor's address
// while you test. In production, set it to the number of proxies you really have.
package main

import (
	"cmp"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"os"
	"strconv"
	"strings"

	ipwho "github.com/lavrox/ipwho-integration-gin"
)

func main() {
	proxies, err := strconv.Atoi(cmp.Or(os.Getenv("TRUSTED_PROXIES"), "0"))
	if err != nil {
		log.Fatal("TRUSTED_PROXIES must be a number")
	}
	client, err := ipwho.New(ipwho.Config{
		TrustedProxies: proxies,
		Skip:           func(r *http.Request) bool { return r.URL.Path == "/favicon.ico" },
	})
	if err != nil {
		log.Fatal(err)
	}

	mux := http.NewServeMux()
	mux.HandleFunc("GET /{$}", func(w http.ResponseWriter, r *http.Request) {
		info, _ := ipwho.FromContext(r.Context())
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(info)
	})

	// Refused for the listed countries.
	blocked := strings.Split(cmp.Or(os.Getenv("BLOCKED_COUNTRIES"), "AQ"), ",")
	block := ipwho.Must(ipwho.BlockCountries(blocked))
	mux.Handle("GET /shop", block(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		info, _ := ipwho.FromContext(r.Context())
		fmt.Fprintf(w, "Shop open. Prices in %s.\n", cmp.Or(info.Currency, "USD"))
	})))

	// Only for Australia and New Zealand, and refused when the country is unknown.
	anz := ipwho.Must(ipwho.AllowCountries([]string{"AU", "NZ"}, ipwho.BlockUnknown()))
	mux.Handle("GET /anz", anz(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprintln(w, "Kia ora, and g’day.")
	})))

	address := "127.0.0.1:" + cmp.Or(os.Getenv("PORT"), "3000")
	log.Print("http://" + address)
	log.Fatal(http.ListenAndServe(address, client.Middleware(mux)))
}
