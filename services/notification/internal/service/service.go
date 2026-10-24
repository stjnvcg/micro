// Package service turns order events into customer notifications.
package service

import (
	"context"
	"fmt"
	"log/slog"

	"micro.local/pkg/events"
	"micro.local/services/notification/internal/notifier"
)

// Deduper remembers handled event ids. Claim returns false for an event that was already claimed.
type Deduper interface {
	Claim(ctx context.Context, eventID string) (bool, error)
	Release(ctx context.Context, eventID string) error
}

type Service struct {
	notifier notifier.Notifier
	dedupe   Deduper
	log      *slog.Logger
}

func New(n notifier.Notifier, d Deduper, log *slog.Logger) *Service {
	return &Service{notifier: n, dedupe: d, log: log}
}

// HandleOrderEvent notifies the customer about the outcome of an order. SQS delivers at
// least once, so a customer must not get the same message twice: the event id is claimed
// before sending, and the claim is released again if sending fails so that the retry works.
func (s *Service) HandleOrderEvent(ctx context.Context, e events.Envelope) error {
	n, ok, err := build(e)
	if err != nil {
		return err
	}
	if !ok {
		// order.created and future types do not concern the customer yet.
		s.log.Debug("no notification for event", "type", e.Type, "event_id", e.ID)
		return nil
	}

	first, err := s.dedupe.Claim(ctx, e.ID)
	if err != nil {
		// Without the guard we could send twice; fail so the event is retried later.
		return fmt.Errorf("claim event %s: %w", e.ID, err)
	}
	if !first {
		s.log.Info("duplicate event skipped", "event_id", e.ID, "type", e.Type, "order_id", n.OrderID)
		return nil
	}

	if err := s.notifier.Send(ctx, n); err != nil {
		if relErr := s.dedupe.Release(ctx, e.ID); relErr != nil {
			s.log.Warn("could not release claim; the retry will be skipped", "event_id", e.ID, "err", relErr)
		}
		return fmt.Errorf("send %s notification for order %s: %w", e.Type, n.OrderID, err)
	}
	return nil
}

// build maps an event to a notification. ok is false for events that need none.
func build(e events.Envelope) (n notifier.Notification, ok bool, err error) {
	switch e.Type {
	case events.TypeOrderConfirmed:
		var d events.OrderConfirmed
		if err := e.DataAs(&d); err != nil {
			return n, false, err
		}
		return notifier.Notification{
			UserID: d.UserID, OrderID: d.OrderID, Kind: e.Type,
			Subject: "Your order is confirmed",
			Body:    fmt.Sprintf("Good news: order %s is confirmed and will be prepared for shipping.", d.OrderID),
		}, true, nil

	case events.TypeOrderRejected:
		var d events.OrderRejected
		if err := e.DataAs(&d); err != nil {
			return n, false, err
		}
		return notifier.Notification{
			UserID: d.UserID, OrderID: d.OrderID, Kind: e.Type,
			Subject: "We could not complete your order",
			Body:    fmt.Sprintf("Sorry, order %s could not be completed: %s.", d.OrderID, d.Reason),
		}, true, nil

	case events.TypeOrderCancelled:
		var d events.OrderCancelled
		if err := e.DataAs(&d); err != nil {
			return n, false, err
		}
		return notifier.Notification{
			UserID: d.UserID, OrderID: d.OrderID, Kind: e.Type,
			Subject: "Your order was cancelled",
			Body:    fmt.Sprintf("Order %s was cancelled as you requested.", d.OrderID),
		}, true, nil

	default:
		return n, false, nil
	}
}
