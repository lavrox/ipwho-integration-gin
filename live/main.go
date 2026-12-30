// Command live is a one-off check of the real API. Delete after one run.
package main

import (
	"fmt"
	"os"
	"time"

	ipwho "github.com/lavrox/ipwho-integration-gin"
)

func main() {
	if os.Getenv("IPWHO_API_KEY") == "" {
		fail("missing_key")
	}
	client, err := ipwho.New(ipwho.Config{
		Timeout: 15 * time.Second,
		OnError: func(*ipwho.LookupError) {},
	})
	if err != nil {
		fail("config_error")
	}
	info := client.Lookup("91.0.0.1")
	if info.Error != "" {
		fail(info.Error)
	}
	if len(info.CountryCode) != 2 || info.Currency == "" || info.Timezone == "" {
		fail("missing_fields")
	}
	fmt.Printf("LIVE OK country=%s currency=%s timezone=%s\n", info.CountryCode, info.Currency, info.Timezone)
}

func fail(code string) {
	fmt.Println("LIVE FAIL", code)
	os.Exit(1)
}
