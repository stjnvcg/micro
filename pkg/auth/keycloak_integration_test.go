//go:build integration

package auth_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"os"
	"strings"
	"testing"

	"micro.local/pkg/auth"
)

// These tests check the verifier against a real Keycloak with the realm of deploy/keycloak.
// Set TEST_KEYCLOAK_URL (e.g. http://localhost:8180) and run with `-tags integration`.
//
// The tokens' issuer is fixed by KC_HOSTNAME to http://localhost:8180/realms/micro, so
// TEST_KEYCLOAK_URL may point elsewhere (a container reaching the host) while the issuer stays.
const keycloakIssuer = "http://localhost:8180/realms/micro"

func keycloak(t *testing.T) (base string) {
	t.Helper()
	base = os.Getenv("TEST_KEYCLOAK_URL")
	if base == "" {
		t.Skip("TEST_KEYCLOAK_URL not set")
	}
	return strings.TrimRight(base, "/")
}

func keycloakVerifier(t *testing.T, base, audience string) *auth.Verifier {
	t.Helper()
	v, err := auth.NewVerifier(context.Background(), auth.Config{
		Issuer:    keycloakIssuer,
		JWKSURL:   base + "/realms/micro/protocol/openid-connect/certs",
		Audiences: []string{audience},
	})
	if err != nil {
		t.Fatal(err)
	}
	return v
}

// token asks Keycloak for an access token with the given grant.
func token(t *testing.T, base string, form url.Values) string {
	t.Helper()
	resp, err := http.PostForm(base+"/realms/micro/protocol/openid-connect/token", form)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()

	var body struct {
		AccessToken string `json:"access_token"`
		Error       string `json:"error"`
		Description string `json:"error_description"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("token request %v failed: %s %s", form.Get("grant_type"), body.Error, body.Description)
	}
	return body.AccessToken
}

func passwordToken(t *testing.T, base, user string) string {
	return token(t, base, url.Values{"grant_type": {"password"}, "client_id": {"dev-cli"}, "username": {user}, "password": {user}})
}

func TestKeycloakCustomerToken(t *testing.T) {
	base := keycloak(t)
	c, err := keycloakVerifier(t, base, "micro-api").Verify(context.Background(), passwordToken(t, base, "alice"))
	if err != nil {
		t.Fatal(err)
	}
	if c.Subject == "" || !c.HasScope("orders:read") || !c.HasScope("orders:write") || !c.HasRole("customer") {
		t.Fatalf("unexpected claims for a customer: %+v", c)
	}
	if c.HasRole("admin") {
		t.Fatalf("a customer must not be an admin: %+v", c)
	}
}

func TestKeycloakAdminToken(t *testing.T) {
	base := keycloak(t)
	c, err := keycloakVerifier(t, base, "micro-api").Verify(context.Background(), passwordToken(t, base, "admin"))
	if err != nil {
		t.Fatal(err)
	}
	if !c.HasRole("admin") || !c.HasScope("inventory:write") || !c.HasScope("inventory:read") {
		t.Fatalf("unexpected claims for an admin: %+v", c)
	}
}

func TestKeycloakServiceAccountToken(t *testing.T) {
	base := keycloak(t)
	raw := token(t, base, url.Values{"grant_type": {"client_credentials"}, "client_id": {"service"}, "client_secret": {"dev-service-secret"}})

	c, err := keycloakVerifier(t, base, "micro-api").Verify(context.Background(), raw)
	if err != nil {
		t.Fatal(err)
	}
	// A back-office service manages stock but has no business with customers' orders.
	if !c.HasRole("admin") || !c.HasScope("inventory:write") || c.HasScope("orders:write") {
		t.Fatalf("unexpected claims for the service account: %+v", c)
	}
}

func TestKeycloakTokenIsRefusedForAnotherAudienceOrIssuer(t *testing.T) {
	base := keycloak(t)
	raw := passwordToken(t, base, "alice")

	if _, err := keycloakVerifier(t, base, "some-other-api").Verify(context.Background(), raw); !errors.Is(err, auth.ErrInvalidToken) {
		t.Errorf("another audience: want ErrInvalidToken, got %v", err)
	}

	v, err := auth.NewVerifier(context.Background(), auth.Config{
		Issuer:    "http://localhost:8180/realms/other",
		JWKSURL:   base + "/realms/micro/protocol/openid-connect/certs",
		Audiences: []string{"micro-api"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := v.Verify(context.Background(), raw); !errors.Is(err, auth.ErrInvalidToken) {
		t.Errorf("another issuer: want ErrInvalidToken, got %v", err)
	}
}

func TestKeycloakPasswordGrantIsNotAvailableToTheAppClients(t *testing.T) {
	base := keycloak(t)
	// The web and mobile apps may only use the authorization code flow with PKCE.
	for _, client := range []string{"web", "mobile"} {
		resp, err := http.PostForm(base+"/realms/micro/protocol/openid-connect/token",
			url.Values{"grant_type": {"password"}, "client_id": {client}, "username": {"alice"}, "password": {"alice"}})
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode == http.StatusOK {
			t.Errorf("client %s obtained a token with the password grant", client)
		}
	}
}

func TestKeycloakWrongPasswordGetsNoToken(t *testing.T) {
	base := keycloak(t)
	resp, err := http.PostForm(base+"/realms/micro/protocol/openid-connect/token",
		url.Values{"grant_type": {"password"}, "client_id": {"dev-cli"}, "username": {"alice"}, "password": {"wrong"}})
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()

	var body struct {
		AccessToken string `json:"access_token"`
		Error       string `json:"error"`
	}
	_ = json.NewDecoder(resp.Body).Decode(&body)
	// RFC 6749: a refused grant is 400 invalid_grant.
	if resp.StatusCode != http.StatusBadRequest || body.Error != "invalid_grant" || body.AccessToken != "" {
		t.Fatalf("status %d error %q token %q; want 400 invalid_grant and no token", resp.StatusCode, body.Error, body.AccessToken)
	}
}
