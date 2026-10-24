// Package authtest provides a fake OpenID Connect provider for tests: it publishes a signing
// key set over HTTP and mints access tokens, so services can be tested with real signature
// verification and without running Keycloak.
package authtest

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/go-jose/go-jose/v4"
	"github.com/go-jose/go-jose/v4/jwt"

	"micro.local/pkg/auth"
)

// DefaultAudience is the audience tokens are minted for unless a test says otherwise.
const DefaultAudience = "micro-api"

// IdP is a running fake identity provider.
type IdP struct {
	server *httptest.Server

	mu   sync.Mutex
	keys []signingKey // all published keys; the last one signs new tokens
}

type signingKey struct {
	key *rsa.PrivateKey
	kid string
}

// Start launches the provider. Close it when done.
func Start() (*IdP, error) {
	idp := &IdP{}
	if err := idp.Rotate(); err != nil {
		return nil, err
	}

	mux := http.NewServeMux()
	mux.HandleFunc("GET /jwks", func(w http.ResponseWriter, _ *http.Request) {
		idp.mu.Lock()
		set := jose.JSONWebKeySet{}
		for _, k := range idp.keys {
			set.Keys = append(set.Keys, jose.JSONWebKey{
				Key: &k.key.PublicKey, KeyID: k.kid, Algorithm: string(jose.RS256), Use: "sig",
			})
		}
		idp.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(set)
	})
	idp.server = httptest.NewServer(mux)
	return idp, nil
}

// Rotate adds a new signing key and makes it the one that signs new tokens. Older keys stay
// published, as real providers do during a rotation, so tokens signed before still verify.
func (i *IdP) Rotate() error {
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		return err
	}
	i.mu.Lock()
	defer i.mu.Unlock()
	i.keys = append(i.keys, signingKey{key: key, kid: fmt.Sprintf("test-key-%d", len(i.keys)+1)})
	return nil
}

func (i *IdP) current() signingKey {
	i.mu.Lock()
	defer i.mu.Unlock()
	return i.keys[len(i.keys)-1]
}

// New starts a provider that is closed automatically when the test ends.
func New(t testing.TB) *IdP {
	t.Helper()
	idp, err := Start()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(idp.Close)
	return idp
}

func (i *IdP) Close() { i.server.Close() }

// Issuer is the value of the "iss" claim of the tokens it mints.
func (i *IdP) Issuer() string { return i.server.URL }

// JWKSURL is where verifiers fetch the public keys.
func (i *IdP) JWKSURL() string { return i.server.URL + "/jwks" }

// Config is the verifier configuration that trusts this provider for DefaultAudience.
func (i *IdP) Config() auth.Config {
	return auth.Config{Issuer: i.Issuer(), JWKSURL: i.JWKSURL(), Audiences: []string{DefaultAudience}}
}

// Verifier returns a verifier that trusts this provider.
func (i *IdP) Verifier(ctx context.Context) (*auth.Verifier, error) {
	return auth.NewVerifier(ctx, i.Config())
}

// Token describes an access token to mint. Zero values give a valid token for DefaultAudience
// that expires in an hour; tests override single fields to create invalid ones.
type Token struct {
	Subject  string
	Scopes   []string
	Roles    []string
	Audience string        // default DefaultAudience; "-" omits the claim
	Issuer   string        // default: this provider
	Lifetime time.Duration // default 1h; negative = already expired
	// Extra claims, for example token_use or client_id.
	Extra map[string]any
	// SignWith signs with another key (default: this provider's key), to forge tokens.
	SignWith *rsa.PrivateKey
}

// Sign mints a signed access token.
func (i *IdP) Sign(t Token) string {
	cur := i.current()
	key := t.SignWith
	if key == nil {
		key = cur.key
	}
	raw, err := sign(jose.RS256, jose.JSONWebKey{Key: key, KeyID: cur.kid}, i.claims(t))
	if err != nil {
		panic(fmt.Sprintf("authtest: sign: %v", err)) // only possible with a broken key
	}
	return raw
}

// SignRaw mints a token with an arbitrary algorithm and key, for tests of rejected algorithms.
func (i *IdP) SignRaw(alg jose.SignatureAlgorithm, key any, t Token) (string, error) {
	return sign(alg, jose.JSONWebKey{Key: key, KeyID: i.current().kid}, i.claims(t))
}

func (i *IdP) claims(t Token) map[string]any {
	iss := t.Issuer
	if iss == "" {
		iss = i.Issuer()
	}
	life := t.Lifetime
	if life == 0 {
		life = time.Hour
	}
	now := time.Now()

	c := map[string]any{
		"iss": iss,
		"sub": t.Subject,
		"iat": now.Unix(),
		"exp": now.Add(life).Unix(),
	}
	switch t.Audience {
	case "":
		c["aud"] = DefaultAudience
	case "-":
	default:
		c["aud"] = t.Audience
	}
	if len(t.Scopes) > 0 {
		c["scope"] = joinSpace(t.Scopes)
	}
	if len(t.Roles) > 0 {
		c["realm_access"] = map[string]any{"roles": t.Roles}
	}
	for k, v := range t.Extra {
		c[k] = v
	}
	return c
}

func sign(alg jose.SignatureAlgorithm, key jose.JSONWebKey, claims map[string]any) (string, error) {
	signer, err := jose.NewSigner(jose.SigningKey{Algorithm: alg, Key: key},
		(&jose.SignerOptions{}).WithType("JWT"))
	if err != nil {
		return "", err
	}
	return jwt.Signed(signer).Claims(claims).Serialize()
}

func joinSpace(s []string) string {
	out := ""
	for i, v := range s {
		if i > 0 {
			out += " "
		}
		out += v
	}
	return out
}

// Guard is an auth.Guard for handler tests that skips tokens entirely: every request is
// treated as authenticated with the given claims, and requirements are still enforced.
type Guard struct{ Claims auth.Claims }

func (g Guard) Protect(next http.HandlerFunc, reqs ...auth.Requirement) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		for _, req := range reqs {
			if err := req(g.Claims); err != nil {
				http.Error(w, `{"error":"insufficient permissions"}`, http.StatusForbidden)
				return
			}
		}
		next(w, r.WithContext(auth.WithClaims(r.Context(), g.Claims)))
	}
}
