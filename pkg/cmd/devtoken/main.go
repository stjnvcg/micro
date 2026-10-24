// Command devtoken prints an access token from the local Keycloak, for trying the APIs by hand:
//
//	curl -H "Authorization: Bearer $(go run ./pkg/cmd/devtoken alice)" http://localhost:8090/orders
//
// Users: alice, bob (customers), admin (stock management) and "service" (the back-office client).
//
// DEVELOPMENT ONLY: it uses the fixed passwords and secrets of deploy/keycloak/realm-micro.json.
package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

	"micro.local/pkg/envx"
)

func main() {
	user := "alice"
	if len(os.Args) > 1 {
		user = os.Args[1]
	}
	base := strings.TrimRight(envx.String("KEYCLOAK_URL", "http://localhost:8180"), "/")

	form := url.Values{"grant_type": {"password"}, "client_id": {"dev-cli"}, "username": {user}, "password": {user}}
	if user == "service" {
		form = url.Values{"grant_type": {"client_credentials"}, "client_id": {"service"}, "client_secret": {"dev-service-secret"}}
	}

	token, err := fetch(base+"/realms/micro/protocol/openid-connect/token", form)
	if err != nil {
		fmt.Fprintln(os.Stderr, "devtoken:", err)
		os.Exit(1)
	}
	fmt.Println(token)
}

func fetch(endpoint string, form url.Values) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, strings.NewReader(form.Encode()))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")

	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return "", fmt.Errorf("is Keycloak running (task up)? %w", err)
	}
	defer resp.Body.Close()

	var body struct {
		AccessToken string `json:"access_token"`
		Error       string `json:"error"`
		Description string `json:"error_description"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
		return "", fmt.Errorf("unreadable answer (HTTP %d): %w", resp.StatusCode, err)
	}
	if body.AccessToken == "" {
		return "", fmt.Errorf("no token (HTTP %d): %s %s", resp.StatusCode, body.Error, body.Description)
	}
	return body.AccessToken, nil
}
