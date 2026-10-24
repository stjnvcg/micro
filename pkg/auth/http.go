package auth

import (
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
)

// Requirement is a condition the authenticated caller must meet to reach a route.
type Requirement func(Claims) error

// Scope requires the token to carry scope.
func Scope(scope string) Requirement {
	return func(c Claims) error {
		if !c.HasScope(scope) {
			return fmt.Errorf("missing scope %s", scope)
		}
		return nil
	}
}

// Role requires the caller to have role.
func Role(role string) Requirement {
	return func(c Claims) error {
		if !c.HasRole(role) {
			return fmt.Errorf("missing role %s", role)
		}
		return nil
	}
}

// ServiceAccount requires the caller to be an application acting for itself, not a person.
func ServiceAccount() Requirement {
	return func(c Claims) error {
		if !c.IsServiceAccount() {
			return errors.New("not a service account")
		}
		return nil
	}
}

// AnyOf is met when at least one of reqs is. Use it where two kinds of callers are equally welcome,
// for example an admin user or the back-office service account.
func AnyOf(reqs ...Requirement) Requirement {
	return func(c Claims) error {
		var failures []error
		for _, r := range reqs {
			err := r(c)
			if err == nil {
				return nil
			}
			failures = append(failures, err)
		}
		return fmt.Errorf("none of the alternatives is met: %w", errors.Join(failures...))
	}
}

// Guard authenticates requests and enforces requirements. Services depend on this
// interface, so tests can substitute a fake without any cryptography.
type Guard interface {
	// Protect wraps next: requests without a valid bearer token get 401, authenticated
	// callers that do not meet every requirement get 403. next finds the caller with FromContext.
	Protect(next http.HandlerFunc, reqs ...Requirement) http.HandlerFunc
}

// NewGuard returns the Guard backed by v. Failures are logged without the token.
func NewGuard(v *Verifier, log *slog.Logger) Guard { return &guard{v: v, log: log} }

type guard struct {
	v   *Verifier
	log *slog.Logger
}

func (g *guard) Protect(next http.HandlerFunc, reqs ...Requirement) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		raw, ok := bearerToken(r)
		if !ok {
			unauthorized(w, "")
			return
		}

		claims, err := g.v.Verify(r.Context(), raw)
		switch {
		case errors.Is(err, ErrUnavailable):
			g.log.Error("identity provider unavailable", "err", err)
			w.Header().Set("Retry-After", "5")
			writeJSON(w, http.StatusServiceUnavailable, "authentication is temporarily unavailable")
			return
		case err != nil:
			// The reason is for operators only; the client just learns the token is not accepted.
			g.log.Info("token rejected", "reason", err.Error(), "path", r.URL.Path)
			unauthorized(w, "invalid_token")
			return
		}

		for _, req := range reqs {
			if err := req(claims); err != nil {
				g.log.Info("access denied", "subject", claims.Subject, "reason", err.Error(), "path", r.URL.Path)
				writeJSON(w, http.StatusForbidden, "insufficient permissions")
				return
			}
		}

		next(w, r.WithContext(WithClaims(r.Context(), claims)))
	}
}

// bearerToken extracts the token of an "Authorization: Bearer <token>" header.
func bearerToken(r *http.Request) (string, bool) {
	scheme, token, found := strings.Cut(r.Header.Get("Authorization"), " ")
	token = strings.TrimSpace(token)
	if !found || !strings.EqualFold(scheme, "Bearer") || token == "" {
		return "", false
	}
	return token, true
}

func unauthorized(w http.ResponseWriter, oauthError string) {
	challenge := "Bearer"
	if oauthError != "" {
		challenge += ` error="` + oauthError + `"`
	}
	w.Header().Set("WWW-Authenticate", challenge)
	writeJSON(w, http.StatusUnauthorized, "authentication required")
}

func writeJSON(w http.ResponseWriter, status int, msg string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]string{"error": msg})
}
