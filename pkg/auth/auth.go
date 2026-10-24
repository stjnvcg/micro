// Package auth validates OAuth 2.0 access tokens (JWTs) issued by an OpenID Connect
// provider and enforces scopes and roles on HTTP routes.
//
// It is provider-neutral. Keycloak is used for local development and Amazon Cognito in
// AWS; both are supported through the same configuration (issuer, JWKS URL, audience).
package auth

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/coreos/go-oidc/v3/oidc"
)

// ErrInvalidToken is returned for every token that must not be accepted: malformed,
// wrongly signed, expired, issued by someone else, or meant for another audience.
// The reason is deliberately not part of the error so that it cannot leak to clients.
var ErrInvalidToken = errors.New("invalid token")

// ErrUnavailable means the token could not be checked because the identity provider's keys
// could not be fetched. It says nothing about the token itself, so callers should answer
// 503 and let the client retry instead of treating the user as unauthenticated.
var ErrUnavailable = errors.New("identity provider unavailable")

// Config tells the verifier whom to trust.
type Config struct {
	// Issuer is the exact value of the "iss" claim, for example
	// http://localhost:8180/realms/micro (Keycloak) or
	// https://cognito-idp.eu-north-1.amazonaws.com/<pool-id> (Cognito).
	Issuer string
	// JWKSURL is where the issuer publishes its signing keys. It is separate from Issuer
	// because inside a container network the keys may be reachable under another host name.
	JWKSURL string
	// Audiences are the identifiers this API answers to. A token is accepted only if it names
	// one of them in "aud" (Keycloak) or in "client_id" (Cognito access tokens have no "aud";
	// there the audience is the list of app client ids allowed to call the API).
	Audiences []string
}

func (c Config) validate() error {
	for name, v := range map[string]string{"issuer": c.Issuer, "jwks url": c.JWKSURL} {
		u, err := url.Parse(v)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
			return fmt.Errorf("auth: %s must be an http(s) URL, got %q", name, v)
		}
	}
	if len(c.Audiences) == 0 {
		return errors.New("auth: at least one audience is required")
	}
	for _, a := range c.Audiences {
		if strings.TrimSpace(a) == "" {
			return errors.New("auth: audiences must not be blank")
		}
	}
	return nil
}

// Claims is what the services need to know about the caller.
type Claims struct {
	// Subject is the stable id of the user (or of the service account). Resource ownership is based on it.
	Subject string
	// Scopes the token was granted, as "resource:action". A "/" separator (Cognito resource
	// servers) is treated as ":".
	Scopes []string
	// Roles of the user (Keycloak realm roles, Cognito groups).
	Roles []string
	// ClientID is the application the token was issued to, when the provider says so.
	ClientID string
	Expiry   time.Time
}

// IsServiceAccount reports whether the token belongs to an application acting for itself
// (the OAuth client credentials flow) rather than to a person. Such a token has no user
// behind it, so the provider names the client as its subject. Cognito tokens of this kind
// carry no groups, which is why a role cannot be required of them.
func (c Claims) IsServiceAccount() bool { return c.ClientID != "" && c.Subject == c.ClientID }

// HasScope reports whether the token carries scope.
func (c Claims) HasScope(scope string) bool {
	return slices.Contains(c.Scopes, normalizeScope(scope))
}

// HasRole reports whether the caller has role.
func (c Claims) HasRole(role string) bool { return slices.Contains(c.Roles, role) }

func normalizeScope(s string) string { return strings.ReplaceAll(s, "/", ":") }

type claimsKey struct{}

// WithClaims returns a context carrying c. Middleware uses it after authentication; tests can use it directly.
func WithClaims(ctx context.Context, c Claims) context.Context {
	return context.WithValue(ctx, claimsKey{}, c)
}

// FromContext returns the authenticated caller. ok is false on routes that are not protected.
func FromContext(ctx context.Context) (Claims, bool) {
	c, ok := ctx.Value(claimsKey{}).(Claims)
	return c, ok
}

// Verifier validates access tokens against one issuer.
type Verifier struct {
	cfg      Config
	verifier *oidc.IDTokenVerifier
}

// NewVerifier creates a verifier. It does not contact the issuer: keys are fetched on first
// use and cached, so a service can start while the identity provider is still booting.
// ctx bounds the lifetime of the key fetching and should live as long as the service.
func NewVerifier(ctx context.Context, cfg Config) (*Verifier, error) {
	if err := cfg.validate(); err != nil {
		return nil, err
	}
	keys := oidc.NewRemoteKeySet(ctx, cfg.JWKSURL)
	return &Verifier{
		cfg: cfg,
		verifier: oidc.NewVerifier(cfg.Issuer, keys, &oidc.Config{
			// The audience is checked below: go-oidc would require "aud" to equal a client id,
			// but Cognito access tokens carry the client in "client_id" instead.
			SkipClientIDCheck: true,
			// Asymmetric algorithms only. Never HS*: it would let anyone who knows the public
			// key forge tokens, and "none" is rejected by the library.
			SupportedSigningAlgs: []string{oidc.RS256, oidc.ES256},
		}),
	}, nil
}

type rawClaims struct {
	Scope    string   `json:"scope"`
	Scp      []string `json:"scp"`
	ClientID string   `json:"client_id"`
	TokenUse string   `json:"token_use"`
	// Keycloak
	RealmAccess struct {
		Roles []string `json:"roles"`
	} `json:"realm_access"`
	// Cognito
	Groups []string `json:"cognito:groups"`
	// Generic
	Roles []string `json:"roles"`
}

// Verify checks signature, expiry, issuer and audience of a raw bearer token and returns its claims.
func (v *Verifier) Verify(ctx context.Context, raw string) (Claims, error) {
	tok, err := v.verifier.Verify(ctx, raw)
	if err != nil {
		// go-oidc reports a failed key download with this prefix; a test pins the behaviour.
		if strings.Contains(err.Error(), "fetching keys") {
			return Claims{}, fmt.Errorf("%w: %w", ErrUnavailable, err)
		}
		return Claims{}, fmt.Errorf("%w: %w", ErrInvalidToken, err)
	}

	var rc rawClaims
	if err := tok.Claims(&rc); err != nil {
		return Claims{}, fmt.Errorf("%w: unreadable claims", ErrInvalidToken)
	}

	// An ID token proves who logged in; it is not meant to be presented to an API.
	if rc.TokenUse != "" && rc.TokenUse != "access" {
		return Claims{}, fmt.Errorf("%w: token_use %q is not an access token", ErrInvalidToken, rc.TokenUse)
	}
	if !v.acceptsAudience(tok.Audience, rc.ClientID) {
		return Claims{}, fmt.Errorf("%w: not issued for this API", ErrInvalidToken)
	}
	if tok.Subject == "" {
		return Claims{}, fmt.Errorf("%w: no subject", ErrInvalidToken)
	}

	scopes := strings.Fields(rc.Scope)
	scopes = append(scopes, rc.Scp...)
	for i, s := range scopes {
		scopes[i] = normalizeScope(s)
	}

	roles := slices.Concat(rc.RealmAccess.Roles, rc.Groups, rc.Roles)

	return Claims{Subject: tok.Subject, Scopes: scopes, Roles: roles, ClientID: rc.ClientID, Expiry: tok.Expiry}, nil
}

// acceptsAudience reports whether the token names one of the configured audiences, in "aud"
// or, for providers that do not set it, as the "client_id" it was issued to.
func (v *Verifier) acceptsAudience(aud []string, clientID string) bool {
	for _, want := range v.cfg.Audiences {
		if slices.Contains(aud, want) || (clientID != "" && clientID == want) {
			return true
		}
	}
	return false
}
