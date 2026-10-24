package events

import (
	"context"
	"strings"
	"testing"
)

func TestNewAndRoundTrip(t *testing.T) {
	ctx := WithCorrelationID(context.Background(), "corr-1")
	e, err := New(ctx, TypeOrderCreated, "order-service", OrderCreated{
		OrderID: "o1", UserID: "u1", TotalCents: 1000,
		Items: []OrderItem{{ProductID: "p1", Quantity: 2, UnitPriceCents: 500}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if e.ID == "" || e.CorrelationID != "corr-1" || e.OccurredAt.IsZero() {
		t.Fatalf("incomplete envelope: %+v", e)
	}

	body, err := e.Encode()
	if err != nil {
		t.Fatal(err)
	}
	got, err := Decode(body)
	if err != nil {
		t.Fatal(err)
	}
	if got.ID != e.ID || got.Type != TypeOrderCreated || got.Source != "order-service" {
		t.Fatalf("round trip changed the envelope: %+v", got)
	}

	var data OrderCreated
	if err := got.DataAs(&data); err != nil {
		t.Fatal(err)
	}
	if data.OrderID != "o1" || data.TotalCents != 1000 || len(data.Items) != 1 || data.Items[0].Quantity != 2 {
		t.Fatalf("payload changed: %+v", data)
	}
}

func TestEventIDsAreUnique(t *testing.T) {
	a, _ := New(context.Background(), "t", "s", struct{}{})
	b, _ := New(context.Background(), "t", "s", struct{}{})
	if a.ID == b.ID {
		t.Fatal("two events share an id; idempotency would break")
	}
}

func TestNewRejectsUnmarshalableData(t *testing.T) {
	if _, err := New(context.Background(), "t", "s", make(chan int)); err == nil {
		t.Fatal("expected an error for data that cannot be marshaled")
	}
}

func TestDecodeRejectsBadInput(t *testing.T) {
	tests := map[string]string{
		"not json":       `{oops`,
		"empty object":   `{}`,
		"missing id":     `{"type":"t","source":"s","data":{}}`,
		"missing type":   `{"id":"1","source":"s","data":{}}`,
		"missing source": `{"id":"1","type":"t","data":{}}`,
		"missing data":   `{"id":"1","type":"t","source":"s"}`,
	}
	for name, body := range tests {
		t.Run(name, func(t *testing.T) {
			if _, err := Decode([]byte(body)); err == nil {
				t.Fatalf("expected an error for %s", body)
			}
		})
	}
}

func TestEncodeValidates(t *testing.T) {
	if _, err := (Envelope{}).Encode(); err == nil || !strings.Contains(err.Error(), "id") {
		t.Fatalf("expected an id error, got %v", err)
	}
}

func TestCorrelationIDMissing(t *testing.T) {
	if got := CorrelationID(context.Background()); got != "" {
		t.Fatalf("got %q, want empty", got)
	}
}
