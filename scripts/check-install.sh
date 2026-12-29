#!/usr/bin/env bash
# Builds scratch programs that use the two modules the way a project would, and
# checks that the net/http module brings no Gin with it.
set -euo pipefail
repo="$(cd "$(dirname "$0")/.." && pwd)"
scratch="$(mktemp -d)"
trap 'rm -rf "$scratch"' EXIT

mkdir "$scratch/nethttp" "$scratch/gin"

cd "$scratch/nethttp"
cat > main.go <<'GO'
package main

import (
	"fmt"
	"net/http"

	ipwho "github.com/lavrox/ipwho-integration-gin"
)

func main() {
	client, err := ipwho.New(ipwho.Config{APIKey: "not-a-key"})
	if err != nil {
		panic(err)
	}
	_ = client.Middleware(http.NotFoundHandler())
	fmt.Println(client.Lookup("127.0.0.1").Error)
}
GO
go mod init example.com/nethttp
go mod edit -require=github.com/lavrox/ipwho-integration-gin@v0.1.0 \
  -replace=github.com/lavrox/ipwho-integration-gin="$repo"
go mod tidy
test "$(go run .)" = no_public_ip
if go list -m all | grep -v '^example.com' | grep -v '^github.com/lavrox/ipwho-integration-gin '; then
  echo "the net/http module depends on other modules" >&2
  exit 1
fi

cd "$scratch/gin"
cat > main.go <<'GO'
package main

import (
	"fmt"

	"github.com/gin-gonic/gin"
	"github.com/lavrox/ipwho-integration-gin/ginipwho"
)

func main() {
	gin.SetMode(gin.ReleaseMode)
	r := gin.New()
	lookup, err := ginipwho.New(r, ginipwho.Config{APIKey: "not-a-key"})
	if err != nil {
		panic(err)
	}
	r.Use(lookup, ginipwho.Must(ginipwho.BlockCountries([]string{"AQ"})))
	fmt.Println("ready")
}
GO
go mod init example.com/gin
# The same two replace lines as the README gives for use before a release.
go mod edit -require=github.com/lavrox/ipwho-integration-gin/ginipwho@v0.1.0 \
  -replace=github.com/lavrox/ipwho-integration-gin="$repo" \
  -replace=github.com/lavrox/ipwho-integration-gin/ginipwho="$repo/ginipwho"
go mod tidy
test "$(go run .)" = ready
