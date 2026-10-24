package api

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"micro.local/pkg/auth"
	"micro.local/pkg/authtest"
	"micro.local/services/order/internal/domain"
)

const (
	knownID = "11111111-1111-1111-1111-111111111111"
	otherID = "22222222-2222-2222-2222-222222222222"
)

// fakeOrders is a canned Orders implementation; err, when set, is returned by every call.
type fakeOrders struct {
	err       error
	order     domain.Order
	gotUser   string
	gotLimit  int
	gotOffset int
}

func (f *fakeOrders) Create(_ context.Context, userID string, items []domain.Item) (domain.Order, error) {
	f.gotUser = userID
	if f.err != nil {
		return domain.Order{}, f.err
	}
	return domain.Order{ID: knownID, UserID: userID, Status: domain.StatusPending, Items: items}, nil
}

func (f *fakeOrders) Get(_ context.Context, id, userID string) (domain.Order, error) {
	f.gotUser = userID
	if f.err != nil {
		return domain.Order{}, f.err
	}
	if id != knownID || userID != f.order.UserID {
		return domain.Order{}, domain.ErrNotFound
	}
	return f.order, nil
}

func (f *fakeOrders) List(_ context.Context, userID string, limit, offset int) ([]domain.Order, error) {
	f.gotUser, f.gotLimit, f.gotOffset = userID, limit, offset
	return nil, f.err
}

func (f *fakeOrders) Cancel(_ context.Context, id, userID string) (domain.Order, error) {
	if f.err != nil {
		return domain.Order{}, f.err
	}
	o := f.order
	o.Status = domain.StatusCancelled
	return o, nil
}

// idp is a fake identity provider shared by the tests: requests carry real signed tokens,
// so the whole authentication path (signature, expiry, audience, scopes) is exercised.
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

func newHandler(f *fakeOrders) http.Handler {
	verifier, err := idp.Verifier(context.Background())
	if err != nil {
		panic(err)
	}
	log := slog.New(slog.DiscardHandler)
	mux := http.NewServeMux()
	New(f, auth.NewGuard(verifier, log), log).Register(mux)
	return mux
}

var bothScopes = []string{ScopeRead, ScopeWrite}

// serve sends a request as `user`, authenticated with a token that has both order scopes.
// An empty user sends no credentials.
func serve(f *fakeOrders, method, target, user, body string) *httptest.ResponseRecorder {
	if user == "" {
		return serveWith(f, method, target, "", body)
	}
	return serveWith(f, method, target, idp.Sign(authtest.Token{Subject: user, Scopes: bothScopes}), body)
}

func serveWith(f *fakeOrders, method, target, token, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, target, strings.NewReader(body))
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	rec := httptest.NewRecorder()
	newHandler(f).ServeHTTP(rec, req)
	return rec
}

func errorOf(t *testing.T, rec *httptest.ResponseRecorder) string {
	t.Helper()
	var body map[string]string
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("response is not an error object: %q", rec.Body.String())
	}
	return body["error"]
}

var allRoutes = []struct{ method, target, scope string }{
	{"POST", "/orders", ScopeWrite},
	{"GET", "/orders", ScopeRead},
	{"GET", "/orders/" + knownID, ScopeRead},
	{"POST", "/orders/" + knownID + "/cancel", ScopeWrite},
}

func TestEveryRouteRequiresAuthentication(t *testing.T) {
	for _, r := range allRoutes {
		f := &fakeOrders{}
		if rec := serve(f, r.method, r.target, "", `{}`); rec.Code != http.StatusUnauthorized {
			t.Errorf("%s %s without a token: status %d, want 401", r.method, r.target, rec.Code)
		}
		if f.gotUser != "" {
			t.Errorf("%s %s reached the use case without authentication", r.method, r.target)
		}
	}
}

func TestInvalidTokensAreRefused(t *testing.T) {
	forged, _ := rsa.GenerateKey(rand.Reader, 2048)
	tokens := map[string]string{
		"expired":        idp.Sign(authtest.Token{Subject: "u1", Scopes: bothScopes, Lifetime: -time.Minute}),
		"wrong audience": idp.Sign(authtest.Token{Subject: "u1", Scopes: bothScopes, Audience: "another-api"}),
		"wrong issuer":   idp.Sign(authtest.Token{Subject: "u1", Scopes: bothScopes, Issuer: "https://evil.example"}),
		"forged":         idp.Sign(authtest.Token{Subject: "u1", Scopes: bothScopes, SignWith: forged}),
	}
	for name, token := range tokens {
		t.Run(name, func(t *testing.T) {
			f := &fakeOrders{}
			if rec := serveWith(f, "GET", "/orders", token, ""); rec.Code != http.StatusUnauthorized {
				t.Fatalf("status %d, want 401", rec.Code)
			}
			if f.gotUser != "" {
				t.Fatal("the use case ran for an invalid token")
			}
		})
	}
}

func TestEveryRouteChecksItsScope(t *testing.T) {
	for _, r := range allRoutes {
		wrong := ScopeRead
		if r.scope == ScopeRead {
			wrong = ScopeWrite
		}
		for name, scopes := range map[string][]string{"no scopes": nil, "only the other scope": {wrong}, "unrelated scope": {"inventory:write"}} {
			f := &fakeOrders{}
			token := idp.Sign(authtest.Token{Subject: "u1", Scopes: scopes})
			if rec := serveWith(f, r.method, r.target, token, `{"items":[]}`); rec.Code != http.StatusForbidden {
				t.Errorf("%s %s with %s: status %d, want 403", r.method, r.target, name, rec.Code)
			}
			if f.gotUser != "" {
				t.Errorf("%s %s with %s reached the use case", r.method, r.target, name)
			}
		}
	}
}

// The caller is whoever the token says. A client must not be able to act as someone else by
// sending an identity of its own choosing (the old X-User-ID header, or a body field).
func TestCallerIsTheTokenSubjectNotAnythingTheClientSends(t *testing.T) {
	f := &fakeOrders{}
	token := idp.Sign(authtest.Token{Subject: "real-user", Scopes: bothScopes})

	req := httptest.NewRequest("POST", "/orders", strings.NewReader(`{"items":[{"product_id":"p","quantity":1,"unit_price_cents":1}]}`))
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("X-User-ID", "victim")
	rec := httptest.NewRecorder()
	newHandler(f).ServeHTTP(rec, req)

	if rec.Code != http.StatusCreated {
		t.Fatalf("status %d: %s", rec.Code, rec.Body)
	}
	if f.gotUser != "real-user" {
		t.Fatalf("order created for %q, want the token subject real-user", f.gotUser)
	}

	// And the legacy header alone no longer authenticates anyone.
	req = httptest.NewRequest("GET", "/orders", nil)
	req.Header.Set("X-User-ID", "victim")
	rec = httptest.NewRecorder()
	newHandler(&fakeOrders{}).ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("X-User-ID alone: status %d, want 401", rec.Code)
	}
}

func TestOwnershipFollowsTheTokenSubject(t *testing.T) {
	f := &fakeOrders{order: domain.Order{ID: knownID, UserID: "alice", Status: domain.StatusPending}}

	if rec := serve(f, "GET", "/orders/"+knownID, "alice", ""); rec.Code != http.StatusOK {
		t.Errorf("owner: status %d, want 200", rec.Code)
	}
	if rec := serve(f, "GET", "/orders/"+knownID, "bob", ""); rec.Code != http.StatusNotFound {
		t.Errorf("another authenticated user: status %d, want 404 (not 403: the order's existence is not revealed)", rec.Code)
	}
}
func TestCreate(t *testing.T) {
	f := &fakeOrders{}
	rec := serve(f, "POST", "/orders", "u1", `{"items":[{"product_id":"p1","quantity":2,"unit_price_cents":500}]}`)

	if rec.Code != http.StatusCreated {
		t.Fatalf("status %d, want 201: %s", rec.Code, rec.Body)
	}
	if loc := rec.Header().Get("Location"); loc != "/orders/"+knownID {
		t.Errorf("Location = %q", loc)
	}
	if f.gotUser != "u1" {
		t.Errorf("user passed to service = %q, want u1", f.gotUser)
	}
	var o domain.Order
	if err := json.Unmarshal(rec.Body.Bytes(), &o); err != nil || o.ID != knownID {
		t.Fatalf("bad body %q: %v", rec.Body, err)
	}
}

func TestCreateBadRequests(t *testing.T) {
	tests := []struct {
		name string
		body string
		err  error
		want int
	}{
		{"malformed json", `{"items":`, nil, http.StatusBadRequest},
		{"unknown field", `{"items":[],"user_id":"hacker"}`, nil, http.StatusBadRequest},
		{"validation error", `{"items":[]}`, domain.ErrInvalidOrder, http.StatusBadRequest},
		{"body too large", `{"items":[],"x":"` + strings.Repeat("a", maxBodyBytes) + `"}`, nil, http.StatusRequestEntityTooLarge},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			rec := serve(&fakeOrders{err: tt.err}, "POST", "/orders", "u1", tt.body)
			if rec.Code != tt.want {
				t.Fatalf("status %d, want %d: %s", rec.Code, tt.want, rec.Body)
			}
		})
	}
}

func TestGet(t *testing.T) {
	f := &fakeOrders{order: domain.Order{ID: knownID, UserID: "u1", Status: domain.StatusPending}}

	if rec := serve(f, "GET", "/orders/"+knownID, "u1", ""); rec.Code != http.StatusOK {
		t.Errorf("owner: status %d, want 200", rec.Code)
	}
	if rec := serve(f, "GET", "/orders/"+knownID, "u2", ""); rec.Code != http.StatusNotFound {
		t.Errorf("other user: status %d, want 404", rec.Code)
	}
	if rec := serve(f, "GET", "/orders/"+otherID, "u1", ""); rec.Code != http.StatusNotFound {
		t.Errorf("unknown id: status %d, want 404", rec.Code)
	}
	if rec := serve(f, "GET", "/orders/not-a-uuid", "u1", ""); rec.Code != http.StatusNotFound {
		t.Errorf("malformed id: status %d, want 404", rec.Code)
	}
}

func TestListParamsAndEmptyResult(t *testing.T) {
	f := &fakeOrders{}
	rec := serve(f, "GET", "/orders?limit=5&offset=10", "u1", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d", rec.Code)
	}
	if f.gotLimit != 5 || f.gotOffset != 10 || f.gotUser != "u1" {
		t.Errorf("service got user=%q limit=%d offset=%d", f.gotUser, f.gotLimit, f.gotOffset)
	}
	if got := strings.TrimSpace(rec.Body.String()); got != `{"orders":[]}` {
		t.Errorf("empty list body = %s, want {\"orders\":[]}", got)
	}

	for _, q := range []string{"limit=abc", "limit=-1", "offset=x"} {
		if rec := serve(&fakeOrders{}, "GET", "/orders?"+q, "u1", ""); rec.Code != http.StatusBadRequest {
			t.Errorf("?%s: status %d, want 400", q, rec.Code)
		}
	}
}

func TestCancel(t *testing.T) {
	f := &fakeOrders{order: domain.Order{ID: knownID, UserID: "u1", Status: domain.StatusPending}}
	rec := serve(f, "POST", "/orders/"+knownID+"/cancel", "u1", "")
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"CANCELLED"`) {
		t.Fatalf("status %d body %s", rec.Code, rec.Body)
	}

	conflict := &fakeOrders{err: domain.ErrInvalidStatus}
	if rec := serve(conflict, "POST", "/orders/"+knownID+"/cancel", "u1", ""); rec.Code != http.StatusConflict {
		t.Errorf("invalid transition: status %d, want 409", rec.Code)
	}
}

func TestInternalErrorsAreHidden(t *testing.T) {
	f := &fakeOrders{err: errors.New("pq: password authentication failed for user micro")}
	rec := serve(f, "GET", "/orders/"+knownID, "u1", "")

	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("status %d, want 500", rec.Code)
	}
	if msg := errorOf(t, rec); strings.Contains(msg, "password") {
		t.Errorf("internal error leaked to client: %q", msg)
	}
}
