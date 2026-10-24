package domain

import (
	"errors"
	"reflect"
	"testing"
)

func TestAggregateItemsMergesAndSorts(t *testing.T) {
	got, err := AggregateItems([]Item{
		{"b", 1}, {"a", 2}, {"b", 4},
	})
	if err != nil {
		t.Fatal(err)
	}
	want := []Item{{"a", 2}, {"b", 5}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}
}

func TestAggregateItemsRejectsBadInput(t *testing.T) {
	tests := map[string][]Item{
		"no items":      nil,
		"blank product": {{" ", 1}},
		"zero quantity": {{"a", 0}},
		"negative":      {{"a", -2}},
	}
	for name, items := range tests {
		t.Run(name, func(t *testing.T) {
			if _, err := AggregateItems(items); !errors.Is(err, ErrInvalid) {
				t.Fatalf("want ErrInvalid, got %v", err)
			}
		})
	}
}

func TestValidateStock(t *testing.T) {
	tests := []struct {
		product   string
		available int
		wantErr   bool
	}{
		{"p1", 0, false},
		{"p1", MaxStock, false},
		{"", 5, true},
		{"p1", -1, true},
		{"p1", MaxStock + 1, true},
	}
	for _, tt := range tests {
		err := ValidateStock(tt.product, tt.available)
		if (err != nil) != tt.wantErr {
			t.Errorf("ValidateStock(%q, %d) = %v, wantErr %v", tt.product, tt.available, err, tt.wantErr)
		}
		if err != nil && !errors.Is(err, ErrInvalid) {
			t.Errorf("error should wrap ErrInvalid: %v", err)
		}
	}
}
