package service

import (
	"context"
	"errors"
	"log/slog"
	"strings"
	"testing"

	"micro.local/pkg/events"
	"micro.local/services/notification/internal/notifier"
)

type fakeNotifier struct {
	sent []notifier.Notification
	err  error
}

func (f *fakeNotifier) Send(_ context.Context, n notifier.Notification) error {
	if f.err != nil {
		return f.err
	}
	f.sent = append(f.sent, n)
	return nil
}

// fakeDeduper behaves like Redis SETNX.
type fakeDeduper struct {
	claimed    map[string]bool
	claimErr   error
	releaseErr error
	releases   int
}

func newDeduper() *fakeDeduper { return &fakeDeduper{claimed: map[string]bool{}} }

func (d *fakeDeduper) Claim(_ context.Context, id string) (bool, error) {
	if d.claimErr != nil {
		return false, d.claimErr
	}
	if d.claimed[id] {
		return false, nil
	}
	d.claimed[id] = true
	return true, nil
}

func (d *fakeDeduper) Release(_ context.Context, id string) error {
	d.releases++
	delete(d.claimed, id)
	return d.releaseErr
}

func newService(n notifier.Notifier, d Deduper) *Service {
	return New(n, d, slog.New(slog.DiscardHandler))
}

func event(t *testing.T, eventType string, data any) events.Envelope {
	t.Helper()
	e, err := events.New(context.Background(), eventType, "order-service", data)
	if err != nil {
		t.Fatal(err)
	}
	return e
}

func TestNotificationPerEventType(t *testing.T) {
	tests := []struct {
		name     string
		event    events.Envelope
		wantBody string
	}{
		{"confirmed", event(t, events.TypeOrderConfirmed, events.OrderConfirmed{OrderID: "o1", UserID: "u1"}), "confirmed"},
		{"rejected", event(t, events.TypeOrderRejected, events.OrderRejected{OrderID: "o1", UserID: "u1", Reason: "insufficient stock for p1"}), "insufficient stock for p1"},
		{"cancelled", event(t, events.TypeOrderCancelled, events.OrderCancelled{OrderID: "o1", UserID: "u1"}), "cancelled"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := &fakeNotifier{}
			if err := newService(f, newDeduper()).HandleOrderEvent(context.Background(), tt.event); err != nil {
				t.Fatal(err)
			}
			if len(f.sent) != 1 {
				t.Fatalf("sent %d notifications, want 1", len(f.sent))
			}
			n := f.sent[0]
			if n.UserID != "u1" || n.OrderID != "o1" || n.Kind != tt.event.Type || n.Subject == "" || !strings.Contains(n.Body, tt.wantBody) {
				t.Fatalf("unexpected notification: %+v", n)
			}
		})
	}
}

func TestDuplicateDeliveryNotifiesOnce(t *testing.T) {
	f, d := &fakeNotifier{}, newDeduper()
	svc := newService(f, d)
	e := event(t, events.TypeOrderConfirmed, events.OrderConfirmed{OrderID: "o1", UserID: "u1"})

	for i := 0; i < 3; i++ {
		if err := svc.HandleOrderEvent(context.Background(), e); err != nil {
			t.Fatalf("delivery %d: %v", i+1, err)
		}
	}
	if len(f.sent) != 1 {
		t.Fatalf("customer got %d messages for one event, want 1", len(f.sent))
	}
}

func TestDifferentEventsAreNotDeduplicatedTogether(t *testing.T) {
	f := &fakeNotifier{}
	svc := newService(f, newDeduper())
	for _, o := range []string{"o1", "o2"} {
		e := event(t, events.TypeOrderConfirmed, events.OrderConfirmed{OrderID: o, UserID: "u1"})
		if err := svc.HandleOrderEvent(context.Background(), e); err != nil {
			t.Fatal(err)
		}
	}
	if len(f.sent) != 2 {
		t.Fatalf("sent %d, want 2", len(f.sent))
	}
}

func TestFailedSendReleasesTheClaimSoTheRetrySends(t *testing.T) {
	f, d := &fakeNotifier{err: errors.New("smtp down")}, newDeduper()
	svc := newService(f, d)
	e := event(t, events.TypeOrderConfirmed, events.OrderConfirmed{OrderID: "o1", UserID: "u1"})

	if err := svc.HandleOrderEvent(context.Background(), e); err == nil {
		t.Fatal("a failed send must be returned so the message is retried")
	}
	if d.releases != 1 {
		t.Fatalf("claim released %d times, want 1", d.releases)
	}

	f.err = nil // the channel recovers; SQS redelivers the same event
	if err := svc.HandleOrderEvent(context.Background(), e); err != nil {
		t.Fatal(err)
	}
	if len(f.sent) != 1 {
		t.Fatalf("sent %d after the retry, want 1: the retry was wrongly treated as a duplicate", len(f.sent))
	}
}

func TestDeduperOutageFailsInsteadOfRiskingDuplicates(t *testing.T) {
	f := &fakeNotifier{}
	d := newDeduper()
	d.claimErr = errors.New("redis down")
	e := event(t, events.TypeOrderConfirmed, events.OrderConfirmed{OrderID: "o1", UserID: "u1"})

	if err := newService(f, d).HandleOrderEvent(context.Background(), e); err == nil {
		t.Fatal("expected an error so the event is retried once Redis is back")
	}
	if len(f.sent) != 0 {
		t.Fatalf("sent %d notifications without being able to deduplicate", len(f.sent))
	}
}

func TestUnrelatedEventsAreAcknowledgedWithoutSending(t *testing.T) {
	f, d := &fakeNotifier{}, newDeduper()
	svc := newService(f, d)
	for _, typ := range []string{events.TypeOrderCreated, "order.something-new"} {
		if err := svc.HandleOrderEvent(context.Background(), event(t, typ, map[string]string{"order_id": "o1"})); err != nil {
			t.Errorf("%s: %v", typ, err)
		}
	}
	if len(f.sent) != 0 || len(d.claimed) != 0 {
		t.Fatalf("sent %d, claimed %d; unrelated events must be ignored entirely", len(f.sent), len(d.claimed))
	}
}

func TestUndecodablePayloadFails(t *testing.T) {
	bad := events.Envelope{ID: "1", Type: events.TypeOrderConfirmed, Source: "s", Data: []byte(`"nope"`)}
	if err := newService(&fakeNotifier{}, newDeduper()).HandleOrderEvent(context.Background(), bad); err == nil {
		t.Fatal("an undecodable payload must fail (it ends up in the DLQ)")
	}
}
