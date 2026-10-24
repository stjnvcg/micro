package api

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"micro.local/pkg/auth"
	"micro.local/pkg/authtest"
	"micro.local/services/inventory/internal/domain"
)

type fakeInventory struct {
	err         error
	gotProduct  string
	gotQuantity int
}

func (f *fakeInventory) SetStock(_ context.Context, id string, n int) (domain.Stock, error) {
	f.gotProduct, f.gotQuantity = id, n
	if f.err != nil {
		return domain.Stock{}, f.err
	}
	return domain.Stock{ProductID: id, Available: n}, nil
}

func (f *fakeInventory) GetStock(_ context.Context, id string) (domain.Stock, error) {
	if f.err != nil {
		return domain.Stock{}, f.err
	}
	return domain.Stock{ProductID: id, Available: 7}, nil
}

func (f *fakeInventory) GetReservation(_ context.Context, id string) (domain.Reservation, error) {
	if f.err != nil {
		return domain.Reservation{}, f.err
	}
	return domain.Reservation{OrderID: id, Status: domain.ReservationReserved, Items: []domain.Item{{ProductID: "p1", Quantity: 2}}}, nil
}

// idp is a fake identity provider shared by the tests: requests carry real signed tokens.
var idp *authtest.IdP

func TestMain(m *testing.M) {
	var err error
	if idp, err = authtest.Start(); err != nil {
		panic(err)
	}
	code := m.Run()
	idp.Close()
	os.Exit(code)
}

func handler(f *fakeInventory) http.Handler {
	verifier, err := idp.Verifier(context.Background())
	if err != nil {
		panic(err)
	}
	log := slog.New(slog.DiscardHandler)
	mux := http.NewServeMux()
	New(f, auth.NewGuard(verifier, log), log).Register(mux)
	return mux
}

// admin is a token that may do everything on this API.
func admin() string {
	return idp.Sign(authtest.Token{Subject: "admin-1", Scopes: []string{ScopeRead, ScopeWrite}, Roles: []string{RoleAdmin}})
}

func serveWith(f *fakeInventory, method, target, token, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, target, strings.NewReader(body))
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	rec := httptest.NewRecorder()
	handler(f).ServeHTTP(rec, req)
	return rec
}

// serve sends the request as an admin.
func serve(f *fakeInventory, method, target, body string) *httptest.ResponseRecorder {
	return serveWith(f, method, target, admin(), body)
}

var routes = []struct{ method, target, body, scope string }{
	{"PUT", "/stock/p1", `{"available": 3}`, ScopeWrite},
	{"GET", "/stock/p1", "", ScopeRead},
	{"GET", "/reservations/o1", "", ScopeRead},
}

func TestEveryRouteRequiresAuthentication(t *testing.T) {
	for _, r := range routes {
		f := &fakeInventory{}
		if rec := serveWith(f, r.method, r.target, "", r.body); rec.Code != http.StatusUnauthorized {
			t.Errorf("%s %s without a token: status %d, want 401", r.method, r.target, rec.Code)
		}
		if f.gotProduct != "" {
			t.Errorf("%s %s changed stock without authentication", r.method, r.target)
		}
	}
}

// Both halves are needed: the scope (what the client application may do) and the admin role
// (what the user may do).
func TestEveryRouteNeedsTheScopeAndTheAdminRole(t *testing.T) {
	tests := map[string]func(scope string) authtest.Token{
		"admin without the scope (e.g. signed in through the web app)": func(string) authtest.Token {
			return authtest.Token{Subject: "a", Scopes: []string{"orders:read"}, Roles: []string{RoleAdmin}}
		},
		"scope without the admin role (a customer)": func(scope string) authtest.Token {
			return authtest.Token{Subject: "c", Scopes: []string{scope}, Roles: []string{"customer"}}
		},
		"scope and no roles": func(scope string) authtest.Token {
			return authtest.Token{Subject: "c", Scopes: []string{scope}}
		},
	}
	for _, r := range routes {
		for name, mint := range tests {
			f := &fakeInventory{}
			rec := serveWith(f, r.method, r.target, idp.Sign(mint(r.scope)), r.body)
			if rec.Code != http.StatusForbidden {
				t.Errorf("%s %s, %s: status %d, want 403", r.method, r.target, name, rec.Code)
			}
			if f.gotProduct != "" {
				t.Errorf("%s %s, %s: stock was changed", r.method, r.target, name)
			}
		}
	}
}

// A back-office application using the client credentials flow has no user and, with Cognito, no
// groups, so it cannot be asked for the admin role; the scope granted to that client decides.
func TestServiceAccountNeedsOnlyTheScope(t *testing.T) {
	// The verifier of this test accepts the default audience, so that is the client id too.
	svc := func(scopes ...string) string {
		return idp.Sign(authtest.Token{
			Subject: authtest.DefaultAudience, Audience: "-", Scopes: scopes,
			Extra: map[string]any{"client_id": authtest.DefaultAudience},
		})
	}
	f := &fakeInventory{}
	if rec := serveWith(f, "PUT", "/stock/p1", svc(ScopeWrite), `{"available": 4}`); rec.Code != http.StatusOK || f.gotQuantity != 4 {
		t.Errorf("service account with the scope: status %d (quantity %d), want 200", rec.Code, f.gotQuantity)
	}
	if rec := serveWith(&fakeInventory{}, "PUT", "/stock/p1", svc(ScopeRead), `{"available": 4}`); rec.Code != http.StatusForbidden {
		t.Errorf("service account with read scope writing: status %d, want 403", rec.Code)
	}
	if rec := serveWith(&fakeInventory{}, "GET", "/stock/p1", svc("orders:read"), ""); rec.Code != http.StatusForbidden {
		t.Errorf("service account without the inventory scope: status %d, want 403", rec.Code)
	}
}

func TestReadOnlyAdminCannotWrite(t *testing.T) {
	readOnly := idp.Sign(authtest.Token{Subject: "a", Scopes: []string{ScopeRead}, Roles: []string{RoleAdmin}})

	if rec := serveWith(&fakeInventory{}, "GET", "/stock/p1", readOnly, ""); rec.Code != http.StatusOK {
		t.Errorf("read: status %d, want 200", rec.Code)
	}
	f := &fakeInventory{}
	if rec := serveWith(f, "PUT", "/stock/p1", readOnly, `{"available": 99}`); rec.Code != http.StatusForbidden || f.gotProduct != "" {
		t.Errorf("write: status %d (stock touched: %v), want 403 and no change", rec.Code, f.gotProduct != "")
	}
}
func TestSetStock(t *testing.T) {
	f := &fakeInventory{}
	rec := serve(f, "PUT", "/stock/p1", `{"available": 12}`)
	if rec.Code != http.StatusOK || f.gotProduct != "p1" || f.gotQuantity != 12 {
		t.Fatalf("status %d, product %q, quantity %d: %s", rec.Code, f.gotProduct, f.gotQuantity, rec.Body)
	}
	if got := strings.TrimSpace(rec.Body.String()); got != `{"product_id":"p1","available":12}` {
		t.Errorf("body = %s", got)
	}
}

func TestSetStockExplicitZeroIsAllowed(t *testing.T) {
	f := &fakeInventory{}
	if rec := serve(f, "PUT", "/stock/p1", `{"available": 0}`); rec.Code != http.StatusOK {
		t.Fatalf("status %d, want 200 for an explicit 0", rec.Code)
	}
}

func TestSetStockBadBodies(t *testing.T) {
	for name, body := range map[string]string{
		"malformed":     `{"available":`,
		"missing field": `{}`,
		"unknown field": `{"available": 1, "extra": true}`,
		"wrong type":    `{"available": "many"}`,
	} {
		t.Run(name, func(t *testing.T) {
			if rec := serve(&fakeInventory{}, "PUT", "/stock/p1", body); rec.Code != http.StatusBadRequest {
				t.Fatalf("status %d, want 400: %s", rec.Code, rec.Body)
			}
		})
	}
}

func TestErrorMapping(t *testing.T) {
	tests := []struct {
		err  error
		want int
	}{
		{domain.ErrNotFound, http.StatusNotFound},
		{domain.ErrInvalid, http.StatusBadRequest},
		{errors.New("pq: password authentication failed"), http.StatusInternalServerError},
	}
	for _, tt := range tests {
		rec := serve(&fakeInventory{err: tt.err}, "GET", "/stock/p1", "")
		if rec.Code != tt.want {
			t.Errorf("%v: status %d, want %d", tt.err, rec.Code, tt.want)
		}
		if tt.want == http.StatusInternalServerError && strings.Contains(rec.Body.String(), "password") {
			t.Errorf("internal error leaked to the client: %s", rec.Body)
		}
	}
}

func TestGetStockAndReservation(t *testing.T) {
	if rec := serve(&fakeInventory{}, "GET", "/stock/p1", ""); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"available":7`) {
		t.Errorf("stock: status %d body %s", rec.Code, rec.Body)
	}
	rec := serve(&fakeInventory{}, "GET", "/reservations/o1", "")
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"RESERVED"`) || !strings.Contains(rec.Body.String(), `"product_id":"p1"`) {
		t.Errorf("reservation: status %d body %s", rec.Code, rec.Body)
	}
}
