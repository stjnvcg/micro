module micro.local/e2e

go 1.26.0

require micro.local/pkg v0.0.0

require (
	github.com/coreos/go-oidc/v3 v3.21.0 // indirect
	github.com/go-jose/go-jose/v4 v4.1.6 // indirect
	golang.org/x/oauth2 v0.36.0 // indirect
)

replace micro.local/pkg => ../pkg
