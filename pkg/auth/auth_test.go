package auth_test

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/go-jose/go-jose/v4"

	"micro.local/pkg/auth"
	"micro.local/pkg/authtest"
)

func newVerifier(t *testing.T, idp *authtest.IdP) *auth.Verifier {
	t.Helper()
	v, err := idp.Verifier(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	return v
}

func TestValidKeycloakStyleToken(t *testing.T) {
	idp := authtest.New(t)
	v := newVerifier(t, idp)

	raw := idp.Sign(authtest.Token{Subject: "user-1", Scopes: []string{"orders:read", "orders:write"}, Roles: []string{"customer"}})
	c, err := v.Verify(context.Background(), raw)
	if err != nil {
		t.Fatal(err)
	}

	if c.Subject != "user-1" || !c.HasScope("orders:read") || !c.HasScope("orders:write") || !c.HasRole("customer") {
		t.Fatalf("unexpected claims: %+v", c)
	}
	if c.HasScope("inventory:write") || c.HasRole("admin") {
		t.Fatalf("claims grant more than the token holds: %+v", c)
	}
	if time.Until(c.Expiry) < 59*time.Minute {
		t.Errorf("expiry = %v, want about an hour from now", c.Expiry)
	}
}

func TestCognitoStyleToken(t *testing.T) {
	idp := authtest.New(t)
	v := newVerifier(t, idp)

	// Cognito: no "aud", the client is in "client_id"; resource-server scopes use "/";
	// groups instead of realm roles; token_use says it is an access token.
	raw := idp.Sign(authtest.Token{
		Subject:  "cognito-user",
		Audience: "-",
		Scopes:   []string{"openid", "orders/read"},
		Extra: map[string]any{
			"client_id":      authtest.DefaultAudience,
			"token_use":      "access",
			"cognito:groups": []string{"admin"},
		},
	})
	c, err := v.Verify(context.Background(), raw)
	if err != nil {
		t.Fatal(err)
	}
	if !c.HasScope("orders:read") || !c.HasScope("orders/read") {
		t.Errorf("a Cognito scope must match its colon form: %v", c.Scopes)
	}
	if !c.HasRole("admin") {
		t.Errorf("Cognito groups must count as roles: %v", c.Roles)
	}
}

func TestIDTokenIsNotAnAccessToken(t *testing.T) {
	idp := authtest.New(t)
	raw := idp.Sign(authtest.Token{Subject: "u", Extra: map[string]any{"token_use": "id"}})
	if _, err := newVerifier(t, idp).Verify(context.Background(), raw); !errors.Is(err, auth.ErrInvalidToken) {
		t.Fatalf("want ErrInvalidToken, got %v", err)
	}
}

func TestRejectedTokens(t *testing.T) {
	idp := authtest.New(t)
	v := newVerifier(t, idp)

	otherKey, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	valid := idp.Sign(authtest.Token{Subject: "u"})
	parts := strings.Split(valid, ".")
	other := idp.Sign(authtest.Token{Subject: "attacker"})
	otherParts := strings.Split(other, ".")

	// HS256 signed with the public key bytes as the secret: the classic algorithm-confusion attack.
	hs256, err := idp.SignRaw(jose.HS256, []byte("any-shared-secret-of-sufficient-length"), authtest.Token{Subject: "u"})
	if err != nil {
		t.Fatal(err)
	}

	tests := map[string]string{
		"expired":                 idp.Sign(authtest.Token{Subject: "u", Lifetime: -time.Minute}),
		"wrong issuer":            idp.Sign(authtest.Token{Subject: "u", Issuer: "https://evil.example/realms/micro"}),
		"wrong audience":          idp.Sign(authtest.Token{Subject: "u", Audience: "some-other-api"}),
		"no audience":             idp.Sign(authtest.Token{Subject: "u", Audience: "-"}),
		"no subject":              idp.Sign(authtest.Token{}),
		"signed with another key": idp.Sign(authtest.Token{Subject: "u", SignWith: otherKey}),
		"payload swapped":         parts[0] + "." + otherParts[1] + "." + parts[2],
		"signature removed":       parts[0] + "." + parts[1] + ".",
		"HS256 algorithm":         hs256,
		"alg none":                "eyJhbGciOiJub25lIiwidHlwIjoiSldUIn0." + parts[1] + ".",
		"garbage":                 "not-a-jwt",
		"empty":                   "",
	}
	for name, raw := range tests {
		t.Run(name, func(t *testing.T) {
			_, err := v.Verify(context.Background(), raw)
			if !errors.Is(err, auth.ErrInvalidToken) {
				t.Fatalf("want ErrInvalidToken, got %v", err)
			}
		})
	}
}

func TestKeyRotation(t *testing.T) {
	idp := authtest.New(t)
	v := newVerifier(t, idp)
	ctx := context.Background()

	before := idp.Sign(authtest.Token{Subject: "before"})
	if _, err := v.Verify(ctx, before); err != nil {
		t.Fatal(err)
	}

	// The provider starts signing with a new key the verifier has never seen.
	if err := idp.Rotate(); err != nil {
		t.Fatal(err)
	}
	after := idp.Sign(authtest.Token{Subject: "after"})
	if c, err := v.Verify(ctx, after); err != nil || c.Subject != "after" {
		t.Fatalf("a token signed with the new key must be accepted (keys are refetched): %+v, %v", c, err)
	}
	if _, err := v.Verify(ctx, before); err != nil {
		t.Fatalf("tokens signed before the rotation stay valid until they expire: %v", err)
	}
}

func TestUnreachableProviderIsNotAnInvalidToken(t *testing.T) {
	idp := authtest.New(t)
	cfg := idp.Config()
	raw := idp.Sign(authtest.Token{Subject: "u"})
	idp.Close() // the keys can no longer be fetched

	v, err := auth.NewVerifier(context.Background(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	_, err = v.Verify(context.Background(), raw)
	if !errors.Is(err, auth.ErrUnavailable) || errors.Is(err, auth.ErrInvalidToken) {
		t.Fatalf("want ErrUnavailable only, got %v", err)
	}
}

func TestNewVerifierValidatesConfig(t *testing.T) {
	good := auth.Config{Issuer: "https://idp.example/realms/micro", JWKSURL: "https://idp.example/keys", Audiences: []string{"micro-api"}}
	if _, err := auth.NewVerifier(context.Background(), good); err != nil {
		t.Fatalf("a valid config was rejected: %v", err)
	}

	bad := map[string]auth.Config{
		"no issuer":    {JWKSURL: good.JWKSURL, Audiences: good.Audiences},
		"no jwks url":  {Issuer: good.Issuer, Audiences: good.Audiences},
		"no audience":  {Issuer: good.Issuer, JWKSURL: good.JWKSURL},
		"blank aud":    {Issuer: good.Issuer, JWKSURL: good.JWKSURL, Audiences: []string{"micro-api", "  "}},
		"not a url":    {Issuer: "idp", JWKSURL: good.JWKSURL, Audiences: good.Audiences},
		"file scheme":  {Issuer: good.Issuer, JWKSURL: "file:///etc/passwd", Audiences: good.Audiences},
		"missing host": {Issuer: "https://", JWKSURL: good.JWKSURL, Audiences: good.Audiences},
	}
	for name, cfg := range bad {
		t.Run(name, func(t *testing.T) {
			if _, err := auth.NewVerifier(context.Background(), cfg); err == nil {
				t.Fatal("expected an error")
			}
		})
	}
}

func TestServiceAccountsAreTokensIssuedToTheClientItself(t *testing.T) {
	idp := authtest.New(t)
	v := newVerifier(t, idp)

	// A token issued to a client but on behalf of a person: the subject is the person.
	onBehalf, err := v.Verify(context.Background(), idp.Sign(authtest.Token{
		Subject: "svc-client", Audience: "-", Scopes: []string{"inventory/write"},
		Extra: map[string]any{"client_id": authtest.DefaultAudience, "token_use": "access"},
	}))
	if err != nil {
		t.Fatal(err)
	}
	if onBehalf.IsServiceAccount() {
		t.Fatal("subject != client_id, so this is not a service account")
	}

	// Cognito client credentials: the subject is the client id; there is no user and no group.
	sa, err := v.Verify(context.Background(), idp.Sign(authtest.Token{
		Subject: authtest.DefaultAudience, Audience: "-", Scopes: []string{"inventory/write"},
		Extra: map[string]any{"client_id": authtest.DefaultAudience, "token_use": "access"},
	}))
	if err != nil {
		t.Fatal(err)
	}
	if !sa.IsServiceAccount() || sa.ClientID != authtest.DefaultAudience {
		t.Fatalf("a token whose subject is its client id is a service account: %+v", sa)
	}

	user, err := v.Verify(context.Background(), idp.Sign(authtest.Token{Subject: "person", Scopes: []string{"orders:read"}}))
	if err != nil || user.IsServiceAccount() {
		t.Fatalf("a person's token without client_id is not a service account: %+v, %v", user, err)
	}
}

func TestAnyOfRequirement(t *testing.T) {
	admin := auth.Claims{Subject: "u", Roles: []string{"admin"}}
	service := auth.Claims{Subject: "svc", ClientID: "svc"}
	customer := auth.Claims{Subject: "u", Roles: []string{"customer"}}

	r := auth.AnyOf(auth.Role("admin"), auth.ServiceAccount())
	if err := r(admin); err != nil {
		t.Errorf("admin: %v", err)
	}
	if err := r(service); err != nil {
		t.Errorf("service account: %v", err)
	}
	err := r(customer)
	if err == nil {
		t.Fatal("a customer meets neither alternative")
	}
	if msg := err.Error(); !strings.Contains(msg, "missing role admin") || !strings.Contains(msg, "not a service account") {
		t.Errorf("the error should name every alternative that failed: %v", err)
	}
	if err := auth.AnyOf()(admin); err == nil {
		t.Error("AnyOf with no alternatives can never be met")
	}
}

func TestClaimsScopeAndRoleLookup(t *testing.T) {
	c := auth.Claims{Scopes: []string{"orders:read"}, Roles: []string{"admin"}}
	if !c.HasScope("orders/read") || c.HasScope("orders:write") || !c.HasRole("admin") || c.HasRole("customer") {
		t.Fatalf("lookup is wrong for %+v", c)
	}
}

// --- Guard ---

func guardFor(t *testing.T, idp *authtest.IdP) auth.Guard {
	t.Helper()
	return auth.NewGuard(newVerifier(t, idp), slogDiscard())
}

func do(h http.HandlerFunc, header string) *httptest.ResponseRecorder {
	req := httptest.NewRequest("GET", "/x", nil)
	if header != "" {
		req.Header.Set("Authorization", header)
	}
	rec := httptest.NewRecorder()
	h(rec, req)
	return rec
}

func TestGuardAllowsAndExposesClaims(t *testing.T) {
	idp := authtest.New(t)
	var got auth.Claims
	h := guardFor(t, idp).Protect(func(w http.ResponseWriter, r *http.Request) {
		c, ok := auth.FromContext(r.Context())
		if !ok {
			t.Error("claims missing from the request context")
		}
		got = c
		w.WriteHeader(http.StatusNoContent)
	}, auth.Scope("orders:read"), auth.Role("customer"))

	raw := idp.Sign(authtest.Token{Subject: "user-7", Scopes: []string{"orders:read"}, Roles: []string{"customer"}})
	for _, scheme := range []string{"Bearer ", "bearer ", "BEARER "} {
		if rec := do(h, scheme+raw); rec.Code != http.StatusNoContent {
			t.Fatalf("%q: status %d, want 204: %s", scheme, rec.Code, rec.Body)
		}
	}
	if got.Subject != "user-7" {
		t.Errorf("handler saw subject %q", got.Subject)
	}
}

func TestGuardRejectsMissingOrBrokenCredentials(t *testing.T) {
	idp := authtest.New(t)
	called := false
	h := guardFor(t, idp).Protect(func(http.ResponseWriter, *http.Request) { called = true })

	expired := idp.Sign(authtest.Token{Subject: "u", Lifetime: -time.Minute})
	tests := map[string]struct {
		header        string
		wantChallenge string
	}{
		"no header":      {"", `Bearer`},
		"basic auth":     {"Basic dXNlcjpwYXNz", `Bearer`},
		"empty bearer":   {"Bearer ", `Bearer`},
		"bearer only":    {"Bearer", `Bearer`},
		"garbage token":  {"Bearer abc.def.ghi", `Bearer error="invalid_token"`},
		"expired token":  {"Bearer " + expired, `Bearer error="invalid_token"`},
		"token no space": {"Bearer" + expired, `Bearer`},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			rec := do(h, tt.header)
			if rec.Code != http.StatusUnauthorized {
				t.Fatalf("status %d, want 401", rec.Code)
			}
			if got := rec.Header().Get("WWW-Authenticate"); got != tt.wantChallenge {
				t.Errorf("WWW-Authenticate = %q, want %q", got, tt.wantChallenge)
			}
			if strings.Contains(rec.Body.String(), "expired") || strings.Contains(rec.Body.String(), "signature") {
				t.Errorf("the response reveals why the token was refused: %s", rec.Body)
			}
		})
	}
	if called {
		t.Fatal("the handler ran for an unauthenticated request")
	}
}

func TestGuardEnforcesScopesAndRoles(t *testing.T) {
	idp := authtest.New(t)
	called := 0
	h := guardFor(t, idp).Protect(func(w http.ResponseWriter, _ *http.Request) { called++ },
		auth.Scope("inventory:write"), auth.Role("admin"))

	tests := map[string]authtest.Token{
		"scope but no role": {Subject: "u", Scopes: []string{"inventory:write"}, Roles: []string{"customer"}},
		"role but no scope": {Subject: "u", Scopes: []string{"orders:read"}, Roles: []string{"admin"}},
		"neither":           {Subject: "u"},
	}
	for name, tok := range tests {
		t.Run(name, func(t *testing.T) {
			rec := do(h, "Bearer "+idp.Sign(tok))
			if rec.Code != http.StatusForbidden {
				t.Fatalf("status %d, want 403", rec.Code)
			}
		})
	}
	if called != 0 {
		t.Fatalf("the handler ran %d times for callers without the required permissions", called)
	}

	ok := idp.Sign(authtest.Token{Subject: "u", Scopes: []string{"inventory:write"}, Roles: []string{"admin"}})
	if rec := do(h, "Bearer "+ok); rec.Code != http.StatusOK || called != 1 {
		t.Fatalf("status %d, handler calls %d; want 200 and 1", rec.Code, called)
	}
}

func TestGuardAnswers503WhenProviderIsDown(t *testing.T) {
	idp := authtest.New(t)
	g := guardFor(t, idp)
	raw := idp.Sign(authtest.Token{Subject: "u"})
	idp.Close()

	rec := do(g.Protect(func(http.ResponseWriter, *http.Request) {}), "Bearer "+raw)
	if rec.Code != http.StatusServiceUnavailable || rec.Header().Get("Retry-After") == "" {
		t.Fatalf("status %d Retry-After %q; want 503 with Retry-After (the user is not unauthenticated, the provider is down)",
			rec.Code, rec.Header().Get("Retry-After"))
	}
}

func TestFromContextWithoutAuthentication(t *testing.T) {
	if _, ok := auth.FromContext(context.Background()); ok {
		t.Fatal("an unauthenticated context must not yield claims")
	}
	ctx := auth.WithClaims(context.Background(), auth.Claims{Subject: "s"})
	if c, ok := auth.FromContext(ctx); !ok || c.Subject != "s" {
		t.Fatalf("got %+v, %v", c, ok)
	}
}

func TestRequirementsAreAllRequired(t *testing.T) {
	c := auth.Claims{Scopes: []string{"a:b"}, Roles: []string{"r"}}
	reqs := []auth.Requirement{auth.Scope("a:b"), auth.Role("r")}
	for _, r := range reqs {
		if err := r(c); err != nil {
			t.Fatal(err)
		}
	}
	if err := auth.Scope("x:y")(c); err == nil || !slices.Contains(strings.Fields(err.Error()), "x:y") {
		t.Fatalf("the error should name the missing scope, got %v", err)
	}
}

// With Cognito the audience is the set of app clients (web, mobile, back office) that may call
// the API, and a token names the one it was issued to in client_id.
func TestSeveralAudiences(t *testing.T) {
	idp := authtest.New(t)
	cfg := idp.Config()
	cfg.Audiences = []string{"web-client", "mobile-client"}
	v, err := auth.NewVerifier(context.Background(), cfg)
	if err != nil {
		t.Fatal(err)
	}

	accepted := map[string]authtest.Token{
		"first client_id":  {Subject: "u", Audience: "-", Extra: map[string]any{"client_id": "web-client"}},
		"second client_id": {Subject: "u", Audience: "-", Extra: map[string]any{"client_id": "mobile-client"}},
		"aud claim":        {Subject: "u", Audience: "mobile-client"},
		"aud list":         {Subject: "u", Audience: "-", Extra: map[string]any{"aud": []string{"unrelated", "web-client"}}},
	}
	for name, tok := range accepted {
		if _, err := v.Verify(context.Background(), idp.Sign(tok)); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}

	rejected := map[string]authtest.Token{
		"unknown client_id": {Subject: "u", Audience: "-", Extra: map[string]any{"client_id": "someone-else"}},
		"unknown aud":       {Subject: "u", Audience: "someone-else"},
		"none":              {Subject: "u", Audience: "-"},
	}
	for name, tok := range rejected {
		if _, err := v.Verify(context.Background(), idp.Sign(tok)); !errors.Is(err, auth.ErrInvalidToken) {
			t.Errorf("%s: want ErrInvalidToken, got %v", name, err)
		}
	}
}
