// Package api exposes stock management and reservation lookup over HTTP/JSON.
//
// These are administrative endpoints: every route needs a token with the matching inventory
// scope AND either the admin role or a service account. The scope says what the client
// application may do (the customer web and mobile apps are never granted inventory scopes);
// the role says which signed-in users may use an application that has them. Tokens of a
// service account (client credentials) have no user and, with Cognito, no groups, so for them
// the scope granted to that one back-office client is the permission.
package api

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"

	"micro.local/pkg/auth"
	"micro.local/services/inventory/internal/domain"
)

const maxBodyBytes = 1 << 16

// Inventory is the use-case port the handlers depend on.
type Inventory interface {
	SetStock(ctx context.Context, productID string, available int) (domain.Stock, error)
	GetStock(ctx context.Context, productID string) (domain.Stock, error)
	GetReservation(ctx context.Context, orderID string) (domain.Reservation, error)
}

const (
	ScopeRead  = "inventory:read"
	ScopeWrite = "inventory:write"
	RoleAdmin  = "admin"
)

type Handler struct {
	inv   Inventory
	guard auth.Guard
	log   *slog.Logger
}

func New(inv Inventory, guard auth.Guard, log *slog.Logger) *Handler {
	return &Handler{inv: inv, guard: guard, log: log}
}

// Register adds the routes to mux, each behind authentication, its scope and the admin check.
func (h *Handler) Register(mux *http.ServeMux) {
	admin := auth.AnyOf(auth.Role(RoleAdmin), auth.ServiceAccount())

	mux.HandleFunc("PUT /stock/{product_id}", h.guard.Protect(h.setStock, auth.Scope(ScopeWrite), admin))
	mux.HandleFunc("GET /stock/{product_id}", h.guard.Protect(h.getStock, auth.Scope(ScopeRead), admin))
	mux.HandleFunc("GET /reservations/{order_id}", h.guard.Protect(h.getReservation, auth.Scope(ScopeRead), admin))
}

type setStockRequest struct {
	// Available is a pointer so that a missing field is an error, not a silent 0.
	Available *int `json:"available"`
}

func (h *Handler) setStock(w http.ResponseWriter, r *http.Request) {
	var req setStockRequest
	r.Body = http.MaxBytesReader(w, r.Body, maxBodyBytes)
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil || req.Available == nil {
		h.writeError(w, http.StatusBadRequest, `body must be {"available": <number>}`)
		return
	}

	s, err := h.inv.SetStock(r.Context(), r.PathValue("product_id"), *req.Available)
	if err != nil {
		h.fail(w, err)
		return
	}
	h.writeJSON(w, http.StatusOK, s)
}

func (h *Handler) getStock(w http.ResponseWriter, r *http.Request) {
	s, err := h.inv.GetStock(r.Context(), r.PathValue("product_id"))
	if err != nil {
		h.fail(w, err)
		return
	}
	h.writeJSON(w, http.StatusOK, s)
}

func (h *Handler) getReservation(w http.ResponseWriter, r *http.Request) {
	res, err := h.inv.GetReservation(r.Context(), r.PathValue("order_id"))
	if err != nil {
		h.fail(w, err)
		return
	}
	h.writeJSON(w, http.StatusOK, res)
}

// fail maps domain errors to HTTP statuses. Anything unexpected is logged and hidden from the client.
func (h *Handler) fail(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, domain.ErrNotFound):
		h.writeError(w, http.StatusNotFound, "not found")
	case errors.Is(err, domain.ErrInvalid):
		h.writeError(w, http.StatusBadRequest, err.Error())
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
