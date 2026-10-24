//go:build e2e

// Package e2e runs the real order, inventory and notification binaries against the
// local infrastructure (`task up`) and checks the whole saga through their public APIs.
//
// Stop any locally running services first: they would compete for the same queues.
package e2e

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/rsa"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"micro.local/pkg/authtest"
)

const (
	ordersDB    = "postgres://micro:micro@localhost:55432/orders?sslmode=disable"
	inventoryDB = "postgres://micro:micro@localhost:55432/inventory?sslmode=disable"
	redisAddr   = "localhost:6379"
	awsEndpoint = "http://localhost:4566"
)

var stack struct {
	order, inventory, notification *proc
}

// idp stands in for Keycloak/Cognito: it signs the tokens and publishes the keys that the
// services verify them with, so the real verification code runs without a real provider.
var idp *authtest.IdP

// corsOrigin is the one browser origin the order service is configured to accept.
const corsOrigin = "https://app.example.com"

// as returns a token for an ordinary customer: this is what the web and mobile apps get.
func as(user string) string {
	return idp.Sign(authtest.Token{Subject: user, Scopes: []string{"orders:read", "orders:write"}, Roles: []string{"customer"}})
}

// admin returns a token that may manage stock (the admin role with the inventory scopes).
func admin() string {
	return idp.Sign(authtest.Token{Subject: "admin-e2e", Scopes: []string{"inventory:read", "inventory:write"}, Roles: []string{"admin"}})
}

func TestMain(m *testing.M) {
	dir, err := os.MkdirTemp("", "micro-e2e")
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	code := run(m, dir)
	_ = os.RemoveAll(dir)
	os.Exit(code)
}

func run(m *testing.M, dir string) int {
	root, err := filepath.Abs("..")
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	for _, svc := range []string{"order", "inventory", "notification"} {
		if err := build(root, dir, svc); err != nil {
			fmt.Fprintln(os.Stderr, "build", svc+":", err)
			return 1
		}
	}

	if idp, err = authtest.Start(); err != nil {
		fmt.Fprintln(os.Stderr, "start identity provider:", err)
		return 1
	}
	defer idp.Close()
	authEnv := map[string]string{
		"AUTH_ISSUER":   idp.Issuer(),
		"AUTH_JWKS_URL": idp.JWKSURL(),
		"AUTH_AUDIENCE": authtest.DefaultAudience,
	}

	// Consumers first: SNS drops events published while a topic has no subscriptions, and
	// each service creates its queue at startup (EVENTS_AUTO_PROVISION).
	stack.inventory, err = start(dir, "inventory", with(authEnv, map[string]string{"DATABASE_URL": inventoryDB}))
	if err == nil {
		stack.notification, err = start(dir, "notification", map[string]string{"REDIS_ADDR": redisAddr})
	}
	if err == nil {
		stack.order, err = start(dir, "order", with(authEnv, map[string]string{
			"DATABASE_URL": ordersDB, "REDIS_ADDR": redisAddr, "CORS_ALLOWED_ORIGINS": corsOrigin,
		}))
	}
	defer func() {
		for _, p := range []*proc{stack.order, stack.notification, stack.inventory} {
			if p != nil {
				p.stop()
			}
		}
	}()
	if err != nil {
		fmt.Fprintln(os.Stderr, "start:", err)
		return 1
	}
	return m.Run()
}

// with merges settings; later maps win.
func with(maps ...map[string]string) map[string]string {
	out := map[string]string{}
	for _, m := range maps {
		for k, v := range m {
			out[k] = v
		}
	}
	return out
}

func build(root, dir, svc string) error {
	out := filepath.Join(dir, svc)
	if runtime.GOOS == "windows" {
		out += ".exe"
	}
	cmd := exec.Command("go", "build", "-o", out, "./services/"+svc+"/cmd/"+svc)
	cmd.Dir = root
	if b, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("%w\n%s", err, b)
	}
	return nil
}

// proc is a running service whose output is captured.
type proc struct {
	name string
	url  string
	cmd  *exec.Cmd
	out  *syncBuffer
}

type syncBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuffer) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

func start(dir, svc string, env map[string]string) (*proc, error) {
	port, err := freePort()
	if err != nil {
		return nil, err
	}
	exe := filepath.Join(dir, svc)
	if runtime.GOOS == "windows" {
		exe += ".exe"
	}

	cmd := exec.Command(exe)
	cmd.Env = append(os.Environ(),
		"HTTP_ADDR=127.0.0.1:"+port,
		"AWS_ENDPOINT_URL="+awsEndpoint,
		"AWS_REGION=eu-north-1",
		"AWS_ACCESS_KEY_ID=test",
		"AWS_SECRET_ACCESS_KEY=test",
		"EVENTS_AUTO_PROVISION=true",
	)
	for k, v := range env {
		cmd.Env = append(cmd.Env, k+"="+v)
	}
	out := &syncBuffer{}
	cmd.Stdout, cmd.Stderr = out, out
	if err := cmd.Start(); err != nil {
		return nil, err
	}

	p := &proc{name: svc, url: "http://127.0.0.1:" + port, cmd: cmd, out: out}
	if err := p.waitReady(30 * time.Second); err != nil {
		p.stop()
		return nil, fmt.Errorf("%s did not become ready: %w\n--- output ---\n%s", svc, err, out.String())
	}
	return p, nil
}

func (p *proc) waitReady(timeout time.Duration) error {
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		resp, err := http.Get(p.url + "/readyz")
		if err == nil {
			_ = resp.Body.Close()
			if resp.StatusCode == http.StatusOK {
				return nil
			}
		}
		time.Sleep(200 * time.Millisecond)
	}
	return context.DeadlineExceeded
}

func (p *proc) stop() {
	if p.cmd.Process != nil {
		_ = p.cmd.Process.Kill()
		_, _ = p.cmd.Process.Wait()
	}
}

func freePort() (string, error) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return "", err
	}
	defer l.Close()
	_, port, err := net.SplitHostPort(l.Addr().String())
	return port, err
}

// --- helpers ---------------------------------------------------------------

var seq int
var seqMu sync.Mutex

// unique returns a fresh id so scenarios never interfere with each other or earlier runs.
func unique(prefix string) string {
	seqMu.Lock()
	defer seqMu.Unlock()
	seq++
	return fmt.Sprintf("%s-%d-%d", prefix, time.Now().UnixNano(), seq)
}

func call(t *testing.T, method, url, token string, body any) (int, map[string]any) {
	t.Helper()
	var rdr io.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		rdr = bytes.NewReader(b)
	}
	req, err := http.NewRequest(method, url, rdr)
	if err != nil {
		t.Fatal(err)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()

	var out map[string]any
	_ = json.NewDecoder(resp.Body).Decode(&out)
	return resp.StatusCode, out
}

func setStock(t *testing.T, product string, n int) {
	t.Helper()
	if code, out := call(t, "PUT", stack.inventory.url+"/stock/"+product, admin(), map[string]int{"available": n}); code != 200 {
		t.Fatalf("set stock: %d %v", code, out)
	}
}

func stockOf(t *testing.T, product string) int {
	t.Helper()
	code, out := call(t, "GET", stack.inventory.url+"/stock/"+product, admin(), nil)
	if code != 200 {
		t.Fatalf("get stock: %d %v", code, out)
	}
	return int(out["available"].(float64))
}

func placeOrder(t *testing.T, user, product string, qty int) string {
	t.Helper()
	code, out := call(t, "POST", stack.order.url+"/orders", as(user), map[string]any{
		"items": []map[string]any{{"product_id": product, "quantity": qty, "unit_price_cents": 500}},
	})
	if code != 201 {
		t.Fatalf("place order: %d %v", code, out)
	}
	return out["id"].(string)
}

func orderStatus(t *testing.T, user, id string) string {
	t.Helper()
	code, out := call(t, "GET", stack.order.url+"/orders/"+id, as(user), nil)
	if code != 200 {
		t.Fatalf("get order: %d %v", code, out)
	}
	return out["status"].(string)
}

// eventually polls cond until it holds; the saga is asynchronous.
func eventually(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(30 * time.Second)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(150 * time.Millisecond)
	}
	t.Logf("--- order ---\n%s\n--- inventory ---\n%s\n--- notification ---\n%s",
		tail(stack.order.out.String()), tail(stack.inventory.out.String()), tail(stack.notification.out.String()))
	t.Fatalf("timed out waiting for: %s", what)
}

func tail(s string) string {
	lines := strings.Split(strings.TrimSpace(s), "\n")
	if len(lines) > 25 {
		lines = lines[len(lines)-25:]
	}
	return strings.Join(lines, "\n")
}

func reservationStatus(t *testing.T, orderID string) string {
	t.Helper()
	code, out := call(t, "GET", stack.inventory.url+"/reservations/"+orderID, admin(), nil)
	if code != 200 {
		return ""
	}
	return out["status"].(string)
}

// notifications returns the notification-service log entries for an order.
func notifications(orderID string) []map[string]any {
	var found []map[string]any
	for _, line := range strings.Split(stack.notification.out.String(), "\n") {
		var entry map[string]any
		if json.Unmarshal([]byte(line), &entry) != nil || entry["msg"] != "notification sent" || entry["order_id"] != orderID {
			continue
		}
		found = append(found, entry)
	}
	return found
}

func notificationKinds(orderID string) []string {
	var kinds []string
	for _, n := range notifications(orderID) {
		kinds = append(kinds, n["kind"].(string))
	}
	return kinds
}

func contains(list []string, s string) bool {
	for _, v := range list {
		if v == s {
			return true
		}
	}
	return false
}

// --- scenarios ---------------------------------------------------------------

func TestOrderWithEnoughStockIsConfirmed(t *testing.T) {
	product, user := unique("prod"), unique("user")
	setStock(t, product, 10)

	id := placeOrder(t, user, product, 3)
	if got := orderStatus(t, user, id); got != "PENDING" {
		t.Fatalf("a new order must start PENDING, got %s", got)
	}

	eventually(t, "order CONFIRMED", func() bool { return orderStatus(t, user, id) == "CONFIRMED" })
	if got := stockOf(t, product); got != 7 {
		t.Errorf("stock = %d, want 7 after reserving 3 of 10", got)
	}
	if got := reservationStatus(t, id); got != "RESERVED" {
		t.Errorf("reservation = %q, want RESERVED", got)
	}

	eventually(t, "a confirmation notification", func() bool { return contains(notificationKinds(id), "order.confirmed") })
	n := notifications(id)[0]
	if n["user_id"] != user {
		t.Errorf("notification went to %v, want %s", n["user_id"], user)
	}

	// The customer gets exactly one message, even though delivery is at-least-once.
	time.Sleep(2 * time.Second)
	if kinds := notificationKinds(id); len(kinds) != 1 {
		t.Errorf("notifications = %v, want exactly one", kinds)
	}
}

func TestOrderWithoutEnoughStockIsRejected(t *testing.T) {
	product, user := unique("prod"), unique("user")
	setStock(t, product, 1)

	id := placeOrder(t, user, product, 5)
	eventually(t, "order REJECTED", func() bool { return orderStatus(t, user, id) == "REJECTED" })

	if got := stockOf(t, product); got != 1 {
		t.Errorf("stock = %d, want 1: a rejected order must not hold stock", got)
	}
	if got := reservationStatus(t, id); got != "REJECTED" {
		t.Errorf("reservation = %q, want REJECTED", got)
	}

	eventually(t, "a rejection notification", func() bool { return contains(notificationKinds(id), "order.rejected") })
	body, _ := notifications(id)[0]["body"].(string)
	if !strings.Contains(body, "insufficient stock for "+product) {
		t.Errorf("the customer was not told why: %q", body)
	}
}

func TestOrderForUnknownProductIsRejected(t *testing.T) {
	user := unique("user")
	id := placeOrder(t, user, unique("never-stocked"), 1)
	eventually(t, "order REJECTED", func() bool { return orderStatus(t, user, id) == "REJECTED" })
}

func TestConfirmedOrderCannotBeCancelled(t *testing.T) {
	product, user := unique("prod"), unique("user")
	setStock(t, product, 10)

	id := placeOrder(t, user, product, 4)
	eventually(t, "order CONFIRMED", func() bool { return orderStatus(t, user, id) == "CONFIRMED" })
	if got := stockOf(t, product); got != 6 {
		t.Fatalf("stock = %d, want 6", got)
	}

	// Only PENDING orders can be cancelled (returns and refunds are a separate flow that does
	// not exist yet), so cancelling must be refused and the stock must stay held.
	if code, _ := call(t, "POST", stack.order.url+"/orders/"+id+"/cancel", as(user), nil); code != 409 {
		t.Fatalf("cancelling a CONFIRMED order: status %d, want 409", code)
	}
	if got := stockOf(t, product); got != 6 {
		t.Errorf("stock = %d after a refused cancel, want 6", got)
	}
}

func TestCancellingPendingOrderEndsCancelledAndStockIsNeverLost(t *testing.T) {
	product, user := unique("prod"), unique("user")
	setStock(t, product, 10)

	// Cancel right away, racing the reservation. Whichever event the inventory service sees
	// first, the outcome must be the same: the order is CANCELLED and all 10 units are available.
	id := placeOrder(t, user, product, 4)
	code, out := call(t, "POST", stack.order.url+"/orders/"+id+"/cancel", as(user), nil)
	switch code {
	case 200:
		if out["status"] != "CANCELLED" {
			t.Fatalf("cancel returned %v", out)
		}
	case 409:
		t.Skip("the reservation won the race and the order was already settled; nothing to cancel")
	default:
		t.Fatalf("cancel: %d %v", code, out)
	}

	eventually(t, "stock fully available again", func() bool { return stockOf(t, product) == 10 })
	eventually(t, "reservation closed", func() bool {
		s := reservationStatus(t, id)
		return s == "RELEASED" || s == "CANCELLED"
	})
	eventually(t, "a cancellation notification", func() bool { return contains(notificationKinds(id), "order.cancelled") })

	// A late inventory answer must not resurrect the cancelled order.
	time.Sleep(2 * time.Second)
	if got := orderStatus(t, user, id); got != "CANCELLED" {
		t.Errorf("order = %s, want CANCELLED to be final", got)
	}
}

func TestOtherUsersCannotSeeOrWorkOnTheOrder(t *testing.T) {
	product, owner := unique("prod"), unique("user")
	setStock(t, product, 5)
	id := placeOrder(t, owner, product, 1)

	if code, _ := call(t, "GET", stack.order.url+"/orders/"+id, as(unique("intruder")), nil); code != 404 {
		t.Errorf("another user reading the order: status %d, want 404", code)
	}
	if code, _ := call(t, "POST", stack.order.url+"/orders/"+id+"/cancel", as(unique("intruder")), nil); code != 404 {
		t.Errorf("another user cancelling the order: status %d, want 404", code)
	}
}

func TestStockIsNeverOversold(t *testing.T) {
	product := unique("prod")
	setStock(t, product, 3)

	type placed struct{ user, id string }
	var orders []placed
	for i := 0; i < 8; i++ {
		u := unique("user")
		orders = append(orders, placed{u, placeOrder(t, u, product, 1)})
	}

	confirmed, rejected := 0, 0
	eventually(t, "every order settled", func() bool {
		confirmed, rejected = 0, 0
		for _, o := range orders {
			switch orderStatus(t, o.user, o.id) {
			case "CONFIRMED":
				confirmed++
			case "REJECTED":
				rejected++
			}
		}
		return confirmed+rejected == len(orders)
	})

	if confirmed != 3 || rejected != 5 {
		t.Fatalf("confirmed %d / rejected %d, want 3 / 5 for 3 units of stock", confirmed, rejected)
	}
	if got := stockOf(t, product); got != 0 {
		t.Fatalf("stock = %d, want 0", got)
	}
}

// --- security ------------------------------------------------------------------

// rawCall is call with full control over the headers, and it returns the response headers too.
func rawCall(t *testing.T, method, url string, headers map[string]string, body any) (int, http.Header, map[string]any) {
	t.Helper()
	var rdr io.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		rdr = bytes.NewReader(b)
	}
	req, err := http.NewRequest(method, url, rdr)
	if err != nil {
		t.Fatal(err)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()

	var out map[string]any
	_ = json.NewDecoder(resp.Body).Decode(&out)
	return resp.StatusCode, resp.Header, out
}

func TestRequestsWithoutAValidTokenAreRefused(t *testing.T) {
	forged, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	customer := func(tok authtest.Token) string {
		tok.Subject, tok.Scopes, tok.Roles = "mallory", []string{"orders:read", "orders:write", "inventory:read", "inventory:write"}, []string{"admin"}
		return idp.Sign(tok)
	}
	tokens := map[string]string{
		"none":           "",
		"garbage":        "not-a-token",
		"expired":        customer(authtest.Token{Lifetime: -time.Minute}),
		"wrong audience": customer(authtest.Token{Audience: "another-api"}),
		"wrong issuer":   customer(authtest.Token{Issuer: "https://evil.example"}),
		"forged":         customer(authtest.Token{SignWith: forged}),
	}
	targets := []struct{ method, url string }{
		{"GET", stack.order.url + "/orders"},
		{"POST", stack.order.url + "/orders"},
		{"GET", stack.inventory.url + "/stock/anything"},
		{"PUT", stack.inventory.url + "/stock/anything"},
	}
	for name, token := range tokens {
		for _, tg := range targets {
			code, hdr, _ := rawCall(t, tg.method, tg.url, map[string]string{"Authorization": "Bearer " + token}, map[string]any{})
			if token == "" {
				code, hdr, _ = rawCall(t, tg.method, tg.url, nil, map[string]any{})
			}
			if code != 401 {
				t.Errorf("%s token, %s %s: status %d, want 401", name, tg.method, tg.url, code)
			}
			if !strings.HasPrefix(hdr.Get("WWW-Authenticate"), "Bearer") {
				t.Errorf("%s token, %s %s: no Bearer challenge", name, tg.method, tg.url)
			}
		}
	}
}

func TestCustomersCannotManageStock(t *testing.T) {
	product := unique("prod")
	setStock(t, product, 5)

	// An admin who signed in through the web app has the role but not the inventory scopes.
	webAdmin := idp.Sign(authtest.Token{Subject: "a", Scopes: []string{"orders:read", "orders:write"}, Roles: []string{"admin"}})
	// A client with inventory scopes, used by a customer account.
	customerWithScopes := idp.Sign(authtest.Token{Subject: "c", Scopes: []string{"inventory:read", "inventory:write"}, Roles: []string{"customer"}})

	for name, token := range map[string]string{"customer": as(unique("user")), "admin via the web app": webAdmin, "customer with inventory scopes": customerWithScopes} {
		if code, _ := call(t, "PUT", stack.inventory.url+"/stock/"+product, token, map[string]int{"available": 1000000}); code != 403 {
			t.Errorf("%s changing stock: status %d, want 403", name, code)
		}
		if code, _ := call(t, "GET", stack.inventory.url+"/stock/"+product, token, nil); code != 403 {
			t.Errorf("%s reading stock: status %d, want 403", name, code)
		}
	}
	if got := stockOf(t, product); got != 5 {
		t.Fatalf("stock = %d, a refused request must not change it", got)
	}
}

func TestTheClientCannotChooseWhoItIs(t *testing.T) {
	product, alice, bob := unique("prod"), unique("alice"), unique("bob")
	setStock(t, product, 5)

	// Alice orders while claiming, in every way a client could, to be Bob.
	code, _, out := rawCall(t, "POST", stack.order.url+"/orders",
		map[string]string{"Authorization": "Bearer " + as(alice), "X-User-ID": bob},
		map[string]any{"items": []map[string]any{{"product_id": product, "quantity": 1, "unit_price_cents": 100}}})
	if code != 201 {
		t.Fatalf("place order: %d %v", code, out)
	}
	id := out["id"].(string)

	if got := orderStatus(t, alice, id); got == "" {
		t.Fatal("the order should belong to the token's subject")
	}
	if code, _ := call(t, "GET", stack.order.url+"/orders/"+id, as(bob), nil); code != 404 {
		t.Errorf("Bob reading Alice's order: status %d, want 404", code)
	}
	if code, _, _ := rawCall(t, "GET", stack.order.url+"/orders/"+id, map[string]string{"X-User-ID": alice}, nil); code != 401 {
		t.Errorf("X-User-ID alone: status %d, want 401", code)
	}
}

func TestReadOnlyTokenCannotPlaceOrders(t *testing.T) {
	readOnly := idp.Sign(authtest.Token{Subject: unique("user"), Scopes: []string{"orders:read"}, Roles: []string{"customer"}})
	if code, _ := call(t, "GET", stack.order.url+"/orders", readOnly, nil); code != 200 {
		t.Errorf("listing with orders:read: status %d, want 200", code)
	}
	code, _ := call(t, "POST", stack.order.url+"/orders", readOnly, map[string]any{
		"items": []map[string]any{{"product_id": "p", "quantity": 1, "unit_price_cents": 1}},
	})
	if code != 403 {
		t.Errorf("placing an order with orders:read only: status %d, want 403", code)
	}
}

func TestBrowserAppsAreServedThroughCORS(t *testing.T) {
	url := stack.order.url + "/orders"

	// The preflight carries no token and must be answered before authentication.
	code, hdr, _ := rawCall(t, "OPTIONS", url, map[string]string{
		"Origin": corsOrigin, "Access-Control-Request-Method": "POST", "Access-Control-Request-Headers": "authorization,content-type",
	}, nil)
	if code != 204 || hdr.Get("Access-Control-Allow-Origin") != corsOrigin || !strings.Contains(hdr.Get("Access-Control-Allow-Headers"), "Authorization") {
		t.Errorf("preflight from the allowed origin: status %d headers %v", code, hdr)
	}

	if code, hdr, _ := rawCall(t, "OPTIONS", url, map[string]string{"Origin": "https://evil.example", "Access-Control-Request-Method": "POST"}, nil); code != 403 || hdr.Get("Access-Control-Allow-Origin") != "" {
		t.Errorf("preflight from a foreign origin: status %d headers %v; want 403 without permission headers", code, hdr)
	}

	// The real request is authenticated as usual and answered with the CORS headers.
	code, hdr, _ = rawCall(t, "GET", url, map[string]string{"Origin": corsOrigin, "Authorization": "Bearer " + as(unique("user"))}, nil)
	if code != 200 || hdr.Get("Access-Control-Allow-Origin") != corsOrigin || hdr.Get("X-Content-Type-Options") != "nosniff" || hdr.Get("Cache-Control") != "no-store" {
		t.Errorf("request from the allowed origin: status %d headers %v", code, hdr)
	}
	// The inventory service has no allowed origins, so browsers get no permission there.
	if _, hdr, _ := rawCall(t, "GET", stack.inventory.url+"/stock/x", map[string]string{"Origin": corsOrigin, "Authorization": "Bearer " + admin()}, nil); hdr.Get("Access-Control-Allow-Origin") != "" {
		t.Errorf("inventory must not enable CORS unless configured: %v", hdr)
	}
}

func TestHealthEndpointsStayOpen(t *testing.T) {
	for _, p := range []*proc{stack.order, stack.inventory, stack.notification} {
		for _, path := range []string{"/healthz", "/readyz"} {
			if code, _, _ := rawCall(t, "GET", p.url+path, nil, nil); code != 200 {
				t.Errorf("%s%s without a token: status %d, want 200 (probes cannot authenticate)", p.name, path, code)
			}
		}
	}
}
