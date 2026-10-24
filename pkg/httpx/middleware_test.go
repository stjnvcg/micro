package httpx

import (
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"
)

// next records whether the wrapped handler ran, i.e. whether the request reached authentication.
func cors(origins ...string) (http.Handler, *bool) {
	reached := false
	h := CORS(origins)(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		reached = true
		w.WriteHeader(http.StatusOK)
	}))
	return h, &reached
}

func request(h http.Handler, method, origin string, hdr map[string]string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, "/orders", nil)
	if origin != "" {
		req.Header.Set("Origin", origin)
	}
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func TestCORSAllowedOrigin(t *testing.T) {
	h, reached := cors("https://app.example.com")
	rec := request(h, "GET", "https://app.example.com", nil)

	if rec.Code != http.StatusOK || !*reached {
		t.Fatalf("status %d reached %v; a simple request from an allowed origin must pass through", rec.Code, *reached)
	}
	if got := rec.Header().Get("Access-Control-Allow-Origin"); got != "https://app.example.com" {
		t.Errorf("Allow-Origin = %q, want the request origin echoed back", got)
	}
	if rec.Header().Get("Vary") != "Origin" {
		t.Errorf("Vary = %q; caches must key on Origin", rec.Header().Get("Vary"))
	}
}

func TestCORSForeignOriginGetsNoPermission(t *testing.T) {
	h, _ := cors("https://app.example.com")
	rec := request(h, "GET", "https://evil.example", nil)
	if got := rec.Header().Get("Access-Control-Allow-Origin"); got != "" {
		t.Fatalf("Allow-Origin = %q for a foreign origin, want none", got)
	}
}

func TestCORSOriginMatchIsExact(t *testing.T) {
	h, _ := cors("https://app.example.com")
	for _, origin := range []string{
		"https://app.example.com.evil.example",
		"http://app.example.com",
		"https://app.example.com:8443",
		"https://APP.example.com",
		"null",
	} {
		if got := request(h, "GET", origin, nil).Header().Get("Access-Control-Allow-Origin"); got != "" {
			t.Errorf("origin %q was allowed", origin)
		}
	}
}

func TestCORSPreflightIsAnsweredWithoutReachingTheHandler(t *testing.T) {
	h, reached := cors("https://app.example.com")
	rec := request(h, "OPTIONS", "https://app.example.com", map[string]string{
		"Access-Control-Request-Method":  "POST",
		"Access-Control-Request-Headers": "authorization, content-type",
	})

	if rec.Code != http.StatusNoContent || *reached {
		t.Fatalf("status %d reached %v; the preflight must be answered here, before authentication", rec.Code, *reached)
	}
	if rec.Header().Get("Access-Control-Allow-Origin") != "https://app.example.com" ||
		rec.Header().Get("Access-Control-Allow-Headers") != "Authorization, Content-Type" ||
		rec.Header().Get("Access-Control-Max-Age") != "600" {
		t.Errorf("incomplete preflight headers: %v", rec.Header())
	}
}

func TestCORSPreflightFromForeignOriginIsRefused(t *testing.T) {
	h, reached := cors("https://app.example.com")
	rec := request(h, "OPTIONS", "https://evil.example", map[string]string{"Access-Control-Request-Method": "POST"})
	if rec.Code != http.StatusForbidden || *reached {
		t.Fatalf("status %d reached %v; want 403 and no handler call", rec.Code, *reached)
	}
}

func TestCORSIgnoresRequestsWithoutOrigin(t *testing.T) {
	h, reached := cors("https://app.example.com")
	rec := request(h, "GET", "", nil)
	if !*reached || rec.Header().Get("Vary") != "" || rec.Header().Get("Access-Control-Allow-Origin") != "" {
		t.Fatalf("a non-browser request must be untouched: reached=%v headers=%v", *reached, rec.Header())
	}
}

func TestCORSDisabledWithoutOrigins(t *testing.T) {
	h, reached := cors()
	rec := request(h, "OPTIONS", "https://app.example.com", map[string]string{"Access-Control-Request-Method": "GET"})
	if !*reached || rec.Header().Get("Access-Control-Allow-Origin") != "" {
		t.Fatal("with no allowed origins CORS must stay out of the way")
	}
}

func TestSecureHeaders(t *testing.T) {
	h := SecureHeaders(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {}))
	rec := request(h, "GET", "", nil)
	if rec.Header().Get("X-Content-Type-Options") != "nosniff" || rec.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("headers = %v", rec.Header())
	}
}

func TestSplitList(t *testing.T) {
	got := SplitList(" https://a.example , ,https://b.example,")
	if want := []string{"https://a.example", "https://b.example"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("got %q, want %q", got, want)
	}
	if got := SplitList(""); got != nil {
		t.Fatalf("got %q, want nil", got)
	}
}
