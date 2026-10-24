// Package api exposes the order use cases over HTTP/JSON.
package api

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"strconv"

	"github.com/google/uuid"

	"micro.local/pkg/auth"
	"micro.local/services/order/internal/domain"
)

const maxBodyBytes = 1 << 20

// Scopes a token needs for the order routes. Which tokens carry them is decided by the
// identity provider; ownership of each order is enforced separately, by the user id (the
// token's subject) that every use case is scoped by.
const (
	ScopeRead  = "orders:read"
	ScopeWrite = "orders:write"
)

// Orders is the use-case port the handlers depend on.
type Orders interface {
	Create(ctx context.Context, userID string, items []domain.Item) (domain.Order, error)
	Get(ctx context.Context, id, userID string) (domain.Order, error)
	List(ctx context.Context, userID string, limit, offset int) ([]domain.Order, error)
	Cancel(ctx context.Context, id, userID string) (domain.Order, error)
}

type Handler struct {
	orders Orders
	guard  auth.Guard
	log    *slog.Logger
}

func New(orders Orders, guard auth.Guard, log *slog.Logger) *Handler {
	return &Handler{orders: orders, guard: guard, log: log}
}

// Register adds the order routes to mux, each behind authentication and its scope.
func (h *Handler) Register(mux *http.ServeMux) {
	mux.HandleFunc("POST /orders", h.protect(h.create, ScopeWrite))
	mux.HandleFunc("GET /orders", h.protect(h.list, ScopeRead))
	mux.HandleFunc("GET /orders/{id}", h.protect(h.get, ScopeRead))
	mux.HandleFunc("POST /orders/{id}/cancel", h.protect(h.cancel, ScopeWrite))
}

type userHandler func(w http.ResponseWriter, r *http.Request, userID string)

// protect requires a valid token with scope and hands the handler the caller's id. The id
// comes only from the verified token: nothing the client sends in headers or body can change it.
func (h *Handler) protect(next userHandler, scope string) http.HandlerFunc {
	return h.guard.Protect(func(w http.ResponseWriter, r *http.Request) {
		claims, ok := auth.FromContext(r.Context())
		if !ok || claims.Subject == "" { // cannot happen behind the guard; fail closed
			h.writeError(w, http.StatusUnauthorized, "authentication required")
			return
		}
		next(w, r, claims.Subject)
	}, auth.Scope(scope))
}

type createRequest struct {
	Items []domain.Item `json:"items"`
}

func (h *Handler) create(w http.ResponseWriter, r *http.Request, userID string) {
	var req createRequest
	if !h.decode(w, r, &req) {
		return
	}

	o, err := h.orders.Create(r.Context(), userID, req.Items)
	if err != nil {
		h.fail(w, err)
		return
	}
	w.Header().Set("Location", "/orders/"+o.ID)
	h.writeJSON(w, http.StatusCreated, o)
}

func (h *Handler) get(w http.ResponseWriter, r *http.Request, userID string) {
	id, ok := h.orderID(w, r)
	if !ok {
		return
	}
	o, err := h.orders.Get(r.Context(), id, userID)
	if err != nil {
		h.fail(w, err)
		return
	}
	h.writeJSON(w, http.StatusOK, o)
}

func (h *Handler) list(w http.ResponseWriter, r *http.Request, userID string) {
	limit, ok := h.intParam(w, r, "limit")
	if !ok {
		return
	}
	offset, ok := h.intParam(w, r, "offset")
	if !ok {
		return
	}

	orders, err := h.orders.List(r.Context(), userID, limit, offset)
	if err != nil {
		h.fail(w, err)
		return
	}
	if orders == nil {
		orders = []domain.Order{}
	}
	h.writeJSON(w, http.StatusOK, map[string]any{"orders": orders})
}

func (h *Handler) cancel(w http.ResponseWriter, r *http.Request, userID string) {
	id, ok := h.orderID(w, r)
	if !ok {
		return
	}
	o, err := h.orders.Cancel(r.Context(), id, userID)
	if err != nil {
		h.fail(w, err)
		return
	}
	h.writeJSON(w, http.StatusOK, o)
}

// orderID returns the {id} path value. A malformed id cannot match any order, so it is a 404.
func (h *Handler) orderID(w http.ResponseWriter, r *http.Request) (string, bool) {
	id := r.PathValue("id")
	if _, err := uuid.Parse(id); err != nil {
		h.writeError(w, http.StatusNotFound, domain.ErrNotFound.Error())
		return "", false
	}
	return id, true
}

func (h *Handler) intParam(w http.ResponseWriter, r *http.Request, name string) (int, bool) {
	raw := r.URL.Query().Get(name)
	if raw == "" {
		return 0, true
	}
	n, err := strconv.Atoi(raw)
	if err != nil || n < 0 {
		h.writeError(w, http.StatusBadRequest, name+" must be a non-negative integer")
		return 0, false
	}
	return n, true
}

func (h *Handler) decode(w http.ResponseWriter, r *http.Request, dst any) bool {
	r.Body = http.MaxBytesReader(w, r.Body, maxBodyBytes)
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(dst); err != nil {
		var tooBig *http.MaxBytesError
		if errors.As(err, &tooBig) {
			h.writeError(w, http.StatusRequestEntityTooLarge, "request body too large")
			return false
		}
		h.writeError(w, http.StatusBadRequest, "invalid JSON body")
		return false
	}
	return true
}

// fail maps domain errors to HTTP statuses. Anything unexpected is logged and hidden from the client.
func (h *Handler) fail(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, domain.ErrNotFound):
		h.writeError(w, http.StatusNotFound, domain.ErrNotFound.Error())
	case errors.Is(err, domain.ErrInvalidOrder):
		h.writeError(w, http.StatusBadRequest, err.Error())
	case errors.Is(err, domain.ErrInvalidStatus):
		h.writeError(w, http.StatusConflict, err.Error())
	default:
		h.log.Error("request failed", "err", err)
		h.writeError(w, http.StatusInternalServerError, "internal error")
	}
}

func (h *Handler) writeError(w http.ResponseWriter, status int, msg string) {
	h.writeJSON(w, status, map[string]string{"error": msg})
}

func (h *Handler) writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	if err := json.NewEncoder(w).Encode(v); err != nil {
		h.log.Warn("write response failed", "err", err)
	}
}
