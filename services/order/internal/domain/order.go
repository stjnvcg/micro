// Package domain holds the order entities and their business rules.
package domain

import (
	"errors"
	"fmt"
	"strings"
	"time"
)

type Status string

const (
	StatusPending   Status = "PENDING"
	StatusConfirmed Status = "CONFIRMED"
	StatusRejected  Status = "REJECTED"
	StatusCancelled Status = "CANCELLED"
)

var (
	ErrNotFound      = errors.New("order not found")
	ErrInvalidOrder  = errors.New("invalid order")
	ErrInvalidStatus = errors.New("invalid status transition")
)

const (
	MaxItems    = 100
	MaxQuantity = 1000
)

type Item struct {
	ProductID      string `json:"product_id"`
	Quantity       int    `json:"quantity"`
	UnitPriceCents int64  `json:"unit_price_cents"`
}

type Order struct {
	ID         string    `json:"id"`
	UserID     string    `json:"user_id"`
	Status     Status    `json:"status"`
	Items      []Item    `json:"items"`
	TotalCents int64     `json:"total_cents"`
	CreatedAt  time.Time `json:"created_at"`
	UpdatedAt  time.Time `json:"updated_at"`
}

// NewOrder validates the input and returns a PENDING order with its total computed.
// ID and timestamps are assigned by the caller (service/store).
func NewOrder(userID string, items []Item) (Order, error) {
	if strings.TrimSpace(userID) == "" {
		return Order{}, fmt.Errorf("%w: user id is required", ErrInvalidOrder)
	}
	if len(items) == 0 {
		return Order{}, fmt.Errorf("%w: at least one item is required", ErrInvalidOrder)
	}
	if len(items) > MaxItems {
		return Order{}, fmt.Errorf("%w: at most %d items allowed", ErrInvalidOrder, MaxItems)
	}

	var total int64
	for i, it := range items {
		if strings.TrimSpace(it.ProductID) == "" {
			return Order{}, fmt.Errorf("%w: item %d: product_id is required", ErrInvalidOrder, i)
		}
		if it.Quantity < 1 || it.Quantity > MaxQuantity {
			return Order{}, fmt.Errorf("%w: item %d: quantity must be between 1 and %d", ErrInvalidOrder, i, MaxQuantity)
		}
		if it.UnitPriceCents < 0 {
			return Order{}, fmt.Errorf("%w: item %d: unit_price_cents must not be negative", ErrInvalidOrder, i)
		}
		total += int64(it.Quantity) * it.UnitPriceCents
	}

	return Order{
		UserID:     userID,
		Status:     StatusPending,
		Items:      append([]Item(nil), items...),
		TotalCents: total,
	}, nil
}

// Cancel moves a PENDING order to CANCELLED. Other states are final or owned by the saga.
func (o *Order) Cancel() error {
	if o.Status != StatusPending {
		return fmt.Errorf("%w: cannot cancel an order in status %s", ErrInvalidStatus, o.Status)
	}
	o.Status = StatusCancelled
	return nil
}
