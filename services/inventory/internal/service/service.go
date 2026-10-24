// Package service implements the inventory use cases.
package service

import (
	"context"
	"fmt"
	"log/slog"

	"micro.local/pkg/events"
	"micro.local/pkg/outbox"
	"micro.local/services/inventory/internal/domain"
)

const eventSource = "inventory-service"

// Store is the persistence port. Reserve and Release are idempotent per event id and
// must store the outbox message in the same transaction as the stock change.
type Store interface {
	Reserve(ctx context.Context, eventID, orderID string, items []domain.Item, onResult func(domain.ReserveResult) (outbox.Message, error)) (domain.ReserveResult, error)
	Release(ctx context.Context, eventID, orderID string) (domain.Outcome, error)
	SetStock(ctx context.Context, productID string, available int) (domain.Stock, error)
	GetStock(ctx context.Context, productID string) (domain.Stock, error)
	GetReservation(ctx context.Context, orderID string) (domain.Reservation, error)
}

type Service struct {
	store Store
	log   *slog.Logger
}

func New(store Store, log *slog.Logger) *Service { return &Service{store: store, log: log} }

// HandleOrderEvent is the inventory side of the saga. order.created reserves stock and
// answers with inventory.reserved or inventory.rejected; order.cancelled returns held stock.
//
// Every effect is idempotent per event id, so redelivered events are acknowledged without
// changing anything. A returned error leaves the message for retry and, eventually, the DLQ.
func (s *Service) HandleOrderEvent(ctx context.Context, e events.Envelope) error {
	if e.CorrelationID != "" {
		ctx = events.WithCorrelationID(ctx, e.CorrelationID)
	}

	switch e.Type {
	case events.TypeOrderCreated:
		var d events.OrderCreated
		if err := e.DataAs(&d); err != nil {
			return err
		}
		return s.reserve(ctx, e, d)

	case events.TypeOrderCancelled:
		var d events.OrderCancelled
		if err := e.DataAs(&d); err != nil {
			return err
		}
		outcome, err := s.store.Release(ctx, e.ID, d.OrderID)
		if err != nil {
			return fmt.Errorf("release order %s: %w", d.OrderID, err)
		}
		s.log.Info("order cancelled", "order_id", d.OrderID, "outcome", outcome, "event_id", e.ID)
		return nil

	default:
		// order.confirmed, order.rejected and future types are not ours: acknowledge them.
		s.log.Debug("ignoring event", "type", e.Type, "event_id", e.ID)
		return nil
	}
}

func (s *Service) reserve(ctx context.Context, e events.Envelope, d events.OrderCreated) error {
	lines := make([]domain.Item, len(d.Items))
	for i, it := range d.Items {
		lines[i] = domain.Item{ProductID: it.ProductID, Quantity: it.Quantity}
	}
	items, err := domain.AggregateItems(lines)
	if err != nil {
		// A producer bug. Retrying cannot fix it, so let it reach the DLQ for inspection.
		return fmt.Errorf("order %s: %w", d.OrderID, err)
	}

	result, err := s.store.Reserve(ctx, e.ID, d.OrderID, items, func(r domain.ReserveResult) (outbox.Message, error) {
		if r.Outcome == domain.OutcomeRejected {
			return message(ctx, events.TypeInventoryRejected, events.InventoryRejected{
				OrderID: d.OrderID, ProductID: r.ProductID, Reason: r.Reason,
			})
		}
		return message(ctx, events.TypeInventoryReserved, events.InventoryReserved{OrderID: d.OrderID})
	})
	if err != nil {
		return fmt.Errorf("reserve order %s: %w", d.OrderID, err)
	}

	s.log.Info("order processed", "order_id", d.OrderID, "outcome", result.Outcome, "product_id", result.ProductID, "event_id", e.ID)
	return nil
}

func (s *Service) SetStock(ctx context.Context, productID string, available int) (domain.Stock, error) {
	if err := domain.ValidateStock(productID, available); err != nil {
		return domain.Stock{}, err
	}
	return s.store.SetStock(ctx, productID, available)
}

func (s *Service) GetStock(ctx context.Context, productID string) (domain.Stock, error) {
	return s.store.GetStock(ctx, productID)
}

func (s *Service) GetReservation(ctx context.Context, orderID string) (domain.Reservation, error) {
	return s.store.GetReservation(ctx, orderID)
}

func message(ctx context.Context, eventType string, data any) (outbox.Message, error) {
	env, err := events.New(ctx, eventType, eventSource, data)
	if err != nil {
		return outbox.Message{}, err
	}
	body, err := env.Encode()
	if err != nil {
		return outbox.Message{}, err
	}
	return outbox.Message{ID: env.ID, Topic: events.TopicInventoryEvents, Type: env.Type, Body: body}, nil
}
