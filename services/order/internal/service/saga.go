package service

import (
	"context"
	"errors"
	"fmt"

	"micro.local/pkg/events"
	"micro.local/pkg/outbox"
	"micro.local/services/order/internal/domain"
)

// HandleInventoryEvent is the order side of the saga: the inventory service answers
// order.created with inventory.reserved or inventory.rejected, which settles a PENDING
// order as CONFIRMED or REJECTED.
//
// It is safe to call more than once with the same event: the status change is a
// compare-and-set from PENDING, so a duplicate (or an answer that arrives after the
// customer cancelled) finds the order no longer PENDING and is acknowledged without effect.
func (s *Service) HandleInventoryEvent(ctx context.Context, e events.Envelope) error {
	// Carry the correlation id of the inventory event into the events we publish.
	if e.CorrelationID != "" {
		ctx = events.WithCorrelationID(ctx, e.CorrelationID)
	}

	switch e.Type {
	case events.TypeInventoryReserved:
		var d events.InventoryReserved
		if err := e.DataAs(&d); err != nil {
			return err
		}
		return s.settle(ctx, d.OrderID, domain.StatusConfirmed, e, func(o domain.Order) (outbox.Message, error) {
			return outboxMessage(ctx, events.TypeOrderConfirmed, events.OrderConfirmed{OrderID: o.ID, UserID: o.UserID})
		})

	case events.TypeInventoryRejected:
		var d events.InventoryRejected
		if err := e.DataAs(&d); err != nil {
			return err
		}
		return s.settle(ctx, d.OrderID, domain.StatusRejected, e, func(o domain.Order) (outbox.Message, error) {
			return outboxMessage(ctx, events.TypeOrderRejected, events.OrderRejected{OrderID: o.ID, UserID: o.UserID, Reason: d.Reason})
		})

	default:
		// Not ours: acknowledge so it does not circle through retries and the DLQ.
		s.log.Debug("ignoring event", "type", e.Type, "event_id", e.ID)
		return nil
	}
}

func (s *Service) settle(ctx context.Context, orderID string, to domain.Status, cause events.Envelope, event func(domain.Order) (outbox.Message, error)) error {
	_, err := s.repo.Transition(ctx, orderID, domain.StatusPending, to, s.now(), event)
	switch {
	case err == nil:
		s.log.Info("order settled", "order_id", orderID, "status", to, "event_id", cause.ID)
	case errors.Is(err, domain.ErrInvalidStatus):
		// Already settled or cancelled: a duplicate delivery or a late answer.
		s.log.Info("order no longer pending, event ignored", "order_id", orderID, "wanted", to, "event_id", cause.ID)
	case errors.Is(err, domain.ErrNotFound):
		// Retrying cannot help, and a poison message would only fill the DLQ.
		s.log.Warn("event for unknown order ignored", "order_id", orderID, "event_id", cause.ID)
	default:
		return fmt.Errorf("settle order %s: %w", orderID, err)
	}

	// The cached copy shows the old status.
	if delErr := s.cache.Delete(ctx, cacheKey(orderID)); delErr != nil {
		s.log.Warn("cache delete failed", "key", cacheKey(orderID), "err", delErr)
	}
	return nil
}
