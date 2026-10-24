package domain

import (
	"errors"
	"testing"
)

func TestNewOrder(t *testing.T) {
	tests := []struct {
		name    string
		userID  string
		items   []Item
		wantErr bool
		total   int64
	}{
		{"valid single item", "u1", []Item{{"p1", 2, 500}}, false, 1000},
		{"valid multiple items", "u1", []Item{{"p1", 1, 100}, {"p2", 3, 250}}, false, 850},
		{"free item", "u1", []Item{{"p1", 1, 0}}, false, 0},
		{"missing user", "  ", []Item{{"p1", 1, 100}}, true, 0},
		{"no items", "u1", nil, true, 0},
		{"missing product", "u1", []Item{{"", 1, 100}}, true, 0},
		{"zero quantity", "u1", []Item{{"p1", 0, 100}}, true, 0},
		{"quantity too large", "u1", []Item{{"p1", MaxQuantity + 1, 100}}, true, 0},
		{"negative price", "u1", []Item{{"p1", 1, -1}}, true, 0},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			o, err := NewOrder(tt.userID, tt.items)
			if tt.wantErr {
				if !errors.Is(err, ErrInvalidOrder) {
					t.Fatalf("want ErrInvalidOrder, got %v", err)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if o.Status != StatusPending {
				t.Errorf("status = %s, want PENDING", o.Status)
			}
			if o.TotalCents != tt.total {
				t.Errorf("total = %d, want %d", o.TotalCents, tt.total)
			}
		})
	}
}

func TestNewOrderTooManyItems(t *testing.T) {
	items := make([]Item, MaxItems+1)
	for i := range items {
		items[i] = Item{"p", 1, 1}
	}
	if _, err := NewOrder("u1", items); !errors.Is(err, ErrInvalidOrder) {
		t.Fatalf("want ErrInvalidOrder, got %v", err)
	}
}

func TestNewOrderCopiesItems(t *testing.T) {
	items := []Item{{"p1", 1, 100}}
	o, _ := NewOrder("u1", items)
	items[0].Quantity = 99
	if o.Items[0].Quantity != 1 {
		t.Fatal("order must not alias the caller's slice")
	}
}

func TestCancel(t *testing.T) {
	for _, s := range []Status{StatusConfirmed, StatusRejected, StatusCancelled} {
		o := Order{Status: s}
		if err := o.Cancel(); !errors.Is(err, ErrInvalidStatus) {
			t.Errorf("cancel from %s: want ErrInvalidStatus, got %v", s, err)
		}
	}

	o := Order{Status: StatusPending}
	if err := o.Cancel(); err != nil {
		t.Fatalf("cancel pending: %v", err)
	}
	if o.Status != StatusCancelled {
		t.Errorf("status = %s, want CANCELLED", o.Status)
	}
}
