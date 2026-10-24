package service

import (
	"context"
	"errors"
	"log/slog"
	"reflect"
	"testing"

	"micro.local/pkg/events"
	"micro.local/pkg/outbox"
	"micro.local/services/inventory/internal/domain"
)

// fakeStore returns scripted results and, like the real store, calls the event builder
// only when it produces a new outcome.
type fakeStore struct {
	reserveResult domain.ReserveResult
	reserveErr    error
	releaseResult domain.Outcome
	releaseErr    error

	reserveCalls []reserveCall
	releaseCalls []string
	built        []outbox.Message
}

type reserveCall struct {
	eventID, orderID string
	items            []domain.Item
}

func (f *fakeStore) Reserve(_ context.Context, eventID, orderID string, items []domain.Item, onResult func(domain.ReserveResult) (outbox.Message, error)) (domain.ReserveResult, error) {
	f.reserveCalls = append(f.reserveCalls, reserveCall{eventID, orderID, items})
	if f.reserveErr != nil {
		return domain.ReserveResult{}, f.reserveErr
	}
	if f.reserveResult.Outcome == domain.OutcomeReserved || f.reserveResult.Outcome == domain.OutcomeRejected {
		msg, err := onResult(f.reserveResult)
		if err != nil {
			return domain.ReserveResult{}, err
		}
		f.built = append(f.built, msg)
	}
	return f.reserveResult, nil
}

func (f *fakeStore) Release(_ context.Context, eventID, orderID string) (domain.Outcome, error) {
	f.releaseCalls = append(f.releaseCalls, eventID+"/"+orderID)
	return f.releaseResult, f.releaseErr
}

func (f *fakeStore) SetStock(_ context.Context, id string, n int) (domain.Stock, error) {
	return domain.Stock{ProductID: id, Available: n}, nil
}
func (f *fakeStore) GetStock(context.Context, string) (domain.Stock, error) {
	return domain.Stock{}, domain.ErrNotFound
}
func (f *fakeStore) GetReservation(context.Context, string) (domain.Reservation, error) {
	return domain.Reservation{}, domain.ErrNotFound
}

func newService(f *fakeStore) *Service {
	return New(f, slog.New(slog.DiscardHandler))
}

func orderCreated(t *testing.T, corr string, d events.OrderCreated) events.Envelope {
	t.Helper()
	e, err := events.New(events.WithCorrelationID(context.Background(), corr), events.TypeOrderCreated, "order-service", d)
	if err != nil {
		t.Fatal(err)
	}
	return e
}

func TestReserveAggregatesItemsAndPublishesReserved(t *testing.T) {
	f := &fakeStore{reserveResult: domain.ReserveResult{Outcome: domain.OutcomeReserved}}
	e := orderCreated(t, "corr-9", events.OrderCreated{OrderID: "o1", UserID: "u1", Items: []events.OrderItem{
		{ProductID: "b", Quantity: 1}, {ProductID: "a", Quantity: 2}, {ProductID: "b", Quantity: 3},
	}})

	if err := newService(f).HandleOrderEvent(context.Background(), e); err != nil {
		t.Fatal(err)
	}

	if len(f.reserveCalls) != 1 {
		t.Fatalf("Reserve called %d times, want 1", len(f.reserveCalls))
	}
	call := f.reserveCalls[0]
	if call.eventID != e.ID || call.orderID != "o1" {
		t.Errorf("Reserve got event %q order %q, want the ids of the incoming event", call.eventID, call.orderID)
	}
	if want := []domain.Item{{ProductID: "a", Quantity: 2}, {ProductID: "b", Quantity: 4}}; !reflect.DeepEqual(call.items, want) {
		t.Errorf("items = %v, want merged and sorted %v", call.items, want)
	}

	env := decode(t, f.built[0])
	var data events.InventoryReserved
	if err := env.DataAs(&data); err != nil {
		t.Fatal(err)
	}
	if env.Type != events.TypeInventoryReserved || data.OrderID != "o1" || env.Source != "inventory-service" || env.CorrelationID != "corr-9" {
		t.Fatalf("unexpected event: %+v %+v", env, data)
	}
}

func TestRejectedResultPublishesReasonAndProduct(t *testing.T) {
	f := &fakeStore{reserveResult: domain.ReserveResult{Outcome: domain.OutcomeRejected, ProductID: "a", Reason: "insufficient stock for a"}}
	e := orderCreated(t, "", events.OrderCreated{OrderID: "o1", Items: []events.OrderItem{{ProductID: "a", Quantity: 1}}})

	if err := newService(f).HandleOrderEvent(context.Background(), e); err != nil {
		t.Fatal(err)
	}

	env := decode(t, f.built[0])
	var data events.InventoryRejected
	if err := env.DataAs(&data); err != nil {
		t.Fatal(err)
	}
	if env.Type != events.TypeInventoryRejected || data.OrderID != "o1" || data.ProductID != "a" || data.Reason != "insufficient stock for a" {
		t.Fatalf("unexpected event: %+v %+v", env, data)
	}
}

func TestDuplicateAndSkippedPublishNothing(t *testing.T) {
	for _, outcome := range []domain.Outcome{domain.OutcomeDuplicate, domain.OutcomeSkipped} {
		f := &fakeStore{reserveResult: domain.ReserveResult{Outcome: outcome}}
		e := orderCreated(t, "", events.OrderCreated{OrderID: "o1", Items: []events.OrderItem{{ProductID: "a", Quantity: 1}}})

		if err := newService(f).HandleOrderEvent(context.Background(), e); err != nil {
			t.Fatalf("%s: %v", outcome, err)
		}
		if len(f.built) != 0 {
			t.Errorf("%s: published %d events, want none", outcome, len(f.built))
		}
	}
}

func TestStoreErrorIsReturnedForRetry(t *testing.T) {
	f := &fakeStore{reserveErr: errors.New("connection reset")}
	e := orderCreated(t, "", events.OrderCreated{OrderID: "o1", Items: []events.OrderItem{{ProductID: "a", Quantity: 1}}})
	if err := newService(f).HandleOrderEvent(context.Background(), e); err == nil {
		t.Fatal("an infrastructure error must be returned so the message is redelivered")
	}
}

func TestInvalidItemsGoToDLQWithoutTouchingStock(t *testing.T) {
	f := &fakeStore{}
	for name, items := range map[string][]events.OrderItem{
		"no items":      nil,
		"zero quantity": {{ProductID: "a", Quantity: 0}},
		"no product":    {{ProductID: "", Quantity: 1}},
	} {
		e := orderCreated(t, "", events.OrderCreated{OrderID: "o1", Items: items})
		if err := newService(f).HandleOrderEvent(context.Background(), e); !errors.Is(err, domain.ErrInvalid) {
			t.Errorf("%s: want ErrInvalid, got %v", name, err)
		}
	}
	if len(f.reserveCalls) != 0 {
		t.Fatalf("Reserve called %d times for invalid orders, want 0", len(f.reserveCalls))
	}
}

func TestCancelledReleasesByEventAndOrder(t *testing.T) {
	f := &fakeStore{releaseResult: domain.OutcomeReleased}
	e, _ := events.New(context.Background(), events.TypeOrderCancelled, "order-service", events.OrderCancelled{OrderID: "o1", UserID: "u1"})

	if err := newService(f).HandleOrderEvent(context.Background(), e); err != nil {
		t.Fatal(err)
	}
	if want := []string{e.ID + "/o1"}; !reflect.DeepEqual(f.releaseCalls, want) {
		t.Fatalf("Release calls = %v, want %v", f.releaseCalls, want)
	}

	f.releaseErr = errors.New("db down")
	if err := newService(f).HandleOrderEvent(context.Background(), e); err == nil {
		t.Fatal("a release failure must be returned for retry")
	}
}

func TestOtherEventTypesAreAcknowledged(t *testing.T) {
	f := &fakeStore{}
	svc := newService(f)
	for _, typ := range []string{events.TypeOrderConfirmed, events.TypeOrderRejected, "order.something-new"} {
		e, _ := events.New(context.Background(), typ, "order-service", map[string]string{"k": "v"})
		if err := svc.HandleOrderEvent(context.Background(), e); err != nil {
			t.Errorf("%s: %v", typ, err)
		}
	}
	if len(f.reserveCalls)+len(f.releaseCalls) != 0 {
		t.Fatal("unrelated events must not touch stock")
	}
}

func TestBadPayloadFails(t *testing.T) {
	bad := events.Envelope{ID: "1", Type: events.TypeOrderCreated, Source: "s", Data: []byte(`"nope"`)}
	if err := newService(&fakeStore{}).HandleOrderEvent(context.Background(), bad); err == nil {
		t.Fatal("an undecodable payload must fail (it ends up in the DLQ)")
	}
}

func TestSetStockValidates(t *testing.T) {
	s := newService(&fakeStore{})
	if _, err := s.SetStock(context.Background(), "p1", -1); !errors.Is(err, domain.ErrInvalid) {
		t.Fatalf("want ErrInvalid, got %v", err)
	}
	if got, err := s.SetStock(context.Background(), "p1", 5); err != nil || got.Available != 5 {
		t.Fatalf("got %+v, %v", got, err)
	}
}

func decode(t *testing.T, m outbox.Message) events.Envelope {
	t.Helper()
	if m.Topic != events.TopicInventoryEvents {
		t.Errorf("topic = %q, want %q", m.Topic, events.TopicInventoryEvents)
	}
	env, err := events.Decode(m.Body)
	if err != nil {
		t.Fatalf("outbox body is not a valid event: %v", err)
	}
	if env.ID != m.ID || env.Type != m.Type {
		t.Errorf("outbox row (%s, %s) disagrees with its envelope (%s, %s)", m.ID, m.Type, env.ID, env.Type)
	}
	return env
}
