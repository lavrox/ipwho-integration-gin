// A Gin server with the middleware. From the ginipwho directory:
//
//	IPWHO_API_KEY=your-key TRUSTED_PROXY=127.0.0.1 go run ./example
//	curl -H 'X-Forwarded-For: 91.0.0.1' http://localhost:3000/
//
// TRUSTED_PROXY=127.0.0.1 lets the header above stand in for a visitor's address
// while you test. In production, list the proxies you really have.
package main

import (
	"cmp"
	"log"
	"net/http"
	"os"
	"strings"

	"github.com/gin-gonic/gin"
	"github.com/lavrox/ipwho-integration-gin/ginipwho"
)

func main() {
	r := gin.Default()

	// Gin trusts every proxy until you say which ones are yours. nil is none.
	var proxies []string
	if proxy := os.Getenv("TRUSTED_PROXY"); proxy != "" {
		proxies = []string{proxy}
	}
	if err := r.SetTrustedProxies(proxies); err != nil {
		log.Fatal(err)
	}

	lookup, err := ginipwho.New(r, ginipwho.Config{
		// The URL's path: c.FullPath() is empty for a path with no route, as this one is.
		Skip: func(c *gin.Context) bool { return c.Request.URL.Path == "/favicon.ico" },
	})
	if err != nil {
		log.Fatal(err)
	}
	r.Use(lookup)

	r.GET("/", func(c *gin.Context) {
		info, _ := ginipwho.Get(c)
		c.JSON(http.StatusOK, info)
	})

	// Refused for the listed countries.
	blocked := strings.Split(cmp.Or(os.Getenv("BLOCKED_COUNTRIES"), "AQ"), ",")
	r.GET("/shop", ginipwho.Must(ginipwho.BlockCountries(blocked)), func(c *gin.Context) {
		info, _ := ginipwho.Get(c)
		c.String(http.StatusOK, "Shop open. Prices in %s.\n", cmp.Or(info.Currency, "USD"))
	})

	// Only for Australia and New Zealand, and refused when the country is unknown.
	anz := r.Group("/anz", ginipwho.Must(ginipwho.AllowCountries([]string{"AU", "NZ"}, ginipwho.BlockUnknown())))
	anz.GET("", func(c *gin.Context) { c.String(http.StatusOK, "Kia ora, and g’day.\n") })

	address := "127.0.0.1:" + cmp.Or(os.Getenv("PORT"), "3000")
	log.Fatal(r.Run(address))
}
