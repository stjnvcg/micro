package service

import (
	"context"
	"errors"
	"testing"

	"micro.local/pkg/events"
	"micro.local/services/order/internal/domain"
)

func inventoryEvent(t *testing.T, eventType, correlationID string, data any) events.Envelope {
	t.Helper()
	e, err := events.New(events.WithCorrelationID(context.Background(), correlationID), eventType, "inventory-service", data)
	if err != nil {
		t.Fatal(err)
	}
	return e
}

func newPendingOrder(t *testing.T) (*Service, *fakeRepo, *fakeCache, domain.Order) {
	t.Helper()
	repo, cache := newFakeRepo(), newFakeCache()
	s := newTestService(repo, cache)
	o, err := s.Create(context.Background(), "u1", items)
	if err != nil {
		t.Fatal(err)
	}
	repo.outbox = nil // only look at what the saga adds
	return s, repo, cache, o
}

func TestReservedConfirmsOrderAndPublishesOrderConfirmed(t *testing.T) {
	s, repo, _, o := newPendingOrder(t)
	ctx := context.Background()
	if _, err := s.Get(ctx, o.ID, "u1"); err != nil { // warm the cache with the PENDING copy
		t.Fatal(err)
	}

	e := inventoryEvent(t, events.TypeInventoryReserved, "corr-7", events.InventoryReserved{OrderID: o.ID})
	if err := s.HandleInventoryEvent(ctx, e); err != nil {
		t.Fatal(err)
	}

	if got := repo.orders[o.ID].Status; got != domain.StatusConfirmed {
		t.Fatalf("status = %s, want CONFIRMED", got)
	}
	if len(repo.outbox) != 1 {
		t.Fatalf("outbox has %d events, want 1", len(repo.outbox))
	}
	env := decodeOutbox(t, repo.outbox[0])
	var data events.OrderConfirmed
	if err := env.DataAs(&data); err != nil {
		t.Fatal(err)
	}
	if env.Type != events.TypeOrderConfirmed || data.OrderID != o.ID || data.UserID != "u1" {
		t.Fatalf("unexpected event: %+v %+v", env, data)
	}
	if env.CorrelationID != "corr-7" {
		t.Errorf("correlation id = %q, want it carried over from the inventory event", env.CorrelationID)
	}

	got, err := s.Get(ctx, o.ID, "u1")
	if err != nil || got.Status != domain.StatusConfirmed {
		t.Fatalf("the cache still serves the old status: %+v, %v", got, err)
	}
}

func TestRejectedRejectsOrderAndPublishesReason(t *testing.T) {
	s, repo, _, o := newPendingOrder(t)

	e := inventoryEvent(t, events.TypeInventoryRejected, "", events.InventoryRejected{OrderID: o.ID, ProductID: "p1", Reason: "insufficient stock"})
	if err := s.HandleInventoryEvent(context.Background(), e); err != nil {
		t.Fatal(err)
	}

	if got := repo.orders[o.ID].Status; got != domain.StatusRejected {
		t.Fatalf("status = %s, want REJECTED", got)
	}
	env := decodeOutbox(t, repo.outbox[0])
	var data events.OrderRejected
	if err := env.DataAs(&data); err != nil {
		t.Fatal(err)
	}
	if env.Type != events.TypeOrderRejected || data.Reason != "insufficient stock" || data.UserID != "u1" {
		t.Fatalf("unexpected event: %+v %+v", env, data)
	}
}

func TestDuplicateEventIsHarmless(t *testing.T) {
	s, repo, _, o := newPendingOrder(t)
	e := inventoryEvent(t, events.TypeInventoryReserved, "", events.InventoryReserved{OrderID: o.ID})

	for i := 0; i < 3; i++ {
		if err := s.HandleInventoryEvent(context.Background(), e); err != nil {
			t.Fatalf("delivery %d: %v", i+1, err)
		}
	}
	if len(repo.outbox) != 1 {
		t.Fatalf("outbox has %d events after 3 deliveries, want exactly 1", len(repo.outbox))
	}
}

func TestLateAnswerAfterCancelIsIgnored(t *testing.T) {
	s, repo, _, o := newPendingOrder(t)
	ctx := context.Background()
	if _, err := s.Cancel(ctx, o.ID, "u1"); err != nil {
		t.Fatal(err)
	}
	repo.outbox = nil

	e := inventoryEvent(t, events.TypeInventoryReserved, "", events.InventoryReserved{OrderID: o.ID})
	if err := s.HandleInventoryEvent(ctx, e); err != nil {
		t.Fatal(err)
	}
	if got := repo.orders[o.ID].Status; got != domain.StatusCancelled {
		t.Fatalf("status = %s, a late reservation must not resurrect a cancelled order", got)
	}
	if len(repo.outbox) != 0 {
		t.Fatalf("an ignored event published %d events", len(repo.outbox))
	}
}

func TestConflictingAnswerDoesNotOverwriteSettledOrder(t *testing.T) {
	s, repo, _, o := newPendingOrder(t)
	ctx := context.Background()

	rejected := inventoryEvent(t, events.TypeInventoryRejected, "", events.InventoryRejected{OrderID: o.ID, Reason: "x"})
	reserved := inventoryEvent(t, events.TypeInventoryReserved, "", events.InventoryReserved{OrderID: o.ID})
	for _, e := range []events.Envelope{rejected, reserved} {
		if err := s.HandleInventoryEvent(ctx, e); err != nil {
			t.Fatal(err)
		}
	}
	if got := repo.orders[o.ID].Status; got != domain.StatusRejected {
		t.Fatalf("status = %s, the first answer must win", got)
	}
}

func TestUnknownOrderIsAcknowledged(t *testing.T) {
	s := newTestService(newFakeRepo(), newFakeCache())
	e := inventoryEvent(t, events.TypeInventoryReserved, "", events.InventoryReserved{OrderID: "no-such-order"})
	if err := s.HandleInventoryEvent(context.Background(), e); err != nil {
		t.Fatalf("a retry cannot create the order, so the event must be acknowledged: %v", err)
	}
}

func TestInfrastructureErrorIsRetried(t *testing.T) {
	s, repo, _, o := newPendingOrder(t)
	repo.transitionErr = errors.New("connection reset")

	e := inventoryEvent(t, events.TypeInventoryReserved, "", events.InventoryReserved{OrderID: o.ID})
	if err := s.HandleInventoryEvent(context.Background(), e); err == nil {
		t.Fatal("an infrastructure error must be returned so the message is redelivered")
	}
}

func TestOtherEventTypesAndBadPayloadsAreHandledSafely(t *testing.T) {
	s, repo, _, _ := newPendingOrder(t)
	ctx := context.Background()

	other := inventoryEvent(t, "inventory.something-new", "", map[string]string{"k": "v"})
	if err := s.HandleInventoryEvent(ctx, other); err != nil {
		t.Fatalf("an unknown event type must be acknowledged, got %v", err)
	}

	bad := events.Envelope{ID: "1", Type: events.TypeInventoryReserved, Source: "s", Data: []byte(`"not an object"`)}
	if err := s.HandleInventoryEvent(ctx, bad); err == nil {
		t.Fatal("an undecodable payload must fail (it ends up in the DLQ)")
	}
	if len(repo.outbox) != 0 {
		t.Fatalf("nothing should have been published, got %d events", len(repo.outbox))
	}
}
