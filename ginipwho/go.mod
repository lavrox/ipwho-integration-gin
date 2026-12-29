module github.com/lavrox/ipwho-integration-gin/ginipwho

go 1.26.0

require (
	github.com/gin-gonic/gin v1.12.0
	github.com/lavrox/ipwho-integration-gin v0.1.0
)

// For work inside this repository. Go ignores it in projects that use the module.
replace github.com/lavrox/ipwho-integration-gin => ../
