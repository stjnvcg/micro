// Package domain holds the inventory entities and rules.
package domain

import (
	"errors"
	"fmt"
	"sort"
	"strings"
)

var (
	ErrNotFound = errors.New("not found")
	ErrInvalid  = errors.New("invalid input")
)

const MaxStock = 1_000_000

type Item struct {
	ProductID string `json:"product_id"`
	Quantity  int    `json:"quantity"`
}

type Stock struct {
	ProductID string `json:"product_id"`
	Available int    `json:"available"`
}

type ReservationStatus string

const (
	// ReservationReserved: stock is held for the order.
	ReservationReserved ReservationStatus = "RESERVED"
	// ReservationRejected: there was not enough stock; nothing is held.
	ReservationRejected ReservationStatus = "REJECTED"
	// ReservationReleased: the order was cancelled and the held stock was returned.
	ReservationReleased ReservationStatus = "RELEASED"
	// ReservationCancelled: the order was cancelled without holding stock (before or instead of a reservation).
	ReservationCancelled ReservationStatus = "CANCELLED"
)

type Reservation struct {
	OrderID string            `json:"order_id"`
	Status  ReservationStatus `json:"status"`
	Reason  string            `json:"reason,omitempty"`
	Items   []Item            `json:"items"`
}

// Outcome says what processing an order event did.
type Outcome string

const (
	// OutcomeDuplicate: this exact event was already processed; nothing changed.
	OutcomeDuplicate Outcome = "duplicate"
	// OutcomeSkipped: the order already has a reservation record (for example it was cancelled first); nothing changed.
	OutcomeSkipped  Outcome = "skipped"
	OutcomeReserved Outcome = "reserved"
	OutcomeRejected Outcome = "rejected"
	// OutcomeReleased: held stock was returned.
	OutcomeReleased Outcome = "released"
	// OutcomeCancelledEarly: the cancel arrived before the reservation; it is recorded so the reservation is skipped later.
	OutcomeCancelledEarly Outcome = "cancelled-early"
	// OutcomeNoop: nothing to undo.
	OutcomeNoop Outcome = "noop"
)

// ReserveResult is what the store reports after trying to reserve an order.
type ReserveResult struct {
	Outcome   Outcome
	ProductID string // the product that ran short, when rejected
	Reason    string
}

// AggregateItems validates order lines and merges lines of the same product, sorted by
// product id. A stable lock order across orders avoids deadlocks between reservations.
func AggregateItems(items []Item) ([]Item, error) {
	if len(items) == 0 {
		return nil, fmt.Errorf("%w: no items", ErrInvalid)
	}
	totals := map[string]int{}
	for i, it := range items {
		if strings.TrimSpace(it.ProductID) == "" {
			return nil, fmt.Errorf("%w: item %d: product_id is required", ErrInvalid, i)
		}
		if it.Quantity < 1 {
			return nil, fmt.Errorf("%w: item %d: quantity must be positive", ErrInvalid, i)
		}
		totals[it.ProductID] += it.Quantity
	}

	out := make([]Item, 0, len(totals))
	for id, q := range totals {
		out = append(out, Item{ProductID: id, Quantity: q})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ProductID < out[j].ProductID })
	return out, nil
}

// ValidateStock checks a stock level set through the API.
func ValidateStock(productID string, available int) error {
	if strings.TrimSpace(productID) == "" {
		return fmt.Errorf("%w: product id is required", ErrInvalid)
	}
	if available < 0 || available > MaxStock {
		return fmt.Errorf("%w: available must be between 0 and %d", ErrInvalid, MaxStock)
	}
	return nil
}
