// Package service implements the order use cases on top of a repository and a cache.
package service

import (
	"context"
	"encoding/json"
	"log/slog"
	"time"

	"github.com/google/uuid"

	"micro.local/pkg/events"
	"micro.local/pkg/outbox"
	"micro.local/services/order/internal/domain"
)

const (
	DefaultListLimit = 20
	MaxListLimit     = 100

	eventSource = "order-service"
)

// Repository is the persistence port. Every method is scoped by user id so a user
// can never read or modify another user's order.
//
// Create and UpdateStatus must store msg in the outbox in the same transaction as the change.
type Repository interface {
	Create(ctx context.Context, o domain.Order, msg outbox.Message) error
	Get(ctx context.Context, id, userID string) (domain.Order, error)
	List(ctx context.Context, userID string, limit, offset int) ([]domain.Order, error)
	// UpdateStatus changes the status only if it is currently `from`.
	// It returns domain.ErrNotFound if the order does not exist for the user
	// and domain.ErrInvalidStatus if it exists but is not in `from`.
	UpdateStatus(ctx context.Context, id, userID string, from, to domain.Status, at time.Time, msg outbox.Message) (domain.Order, error)
	// Transition is UpdateStatus for saga events: it ignores the owner. event builds the
	// outbox message from the updated order and is stored in the same transaction.
	Transition(ctx context.Context, id string, from, to domain.Status, at time.Time, event func(domain.Order) (outbox.Message, error)) (domain.Order, error)
}

// Cache is a byte-oriented key/value cache. Get reports a miss with ok == false.
type Cache interface {
	Get(ctx context.Context, key string) (value []byte, ok bool, err error)
	Set(ctx context.Context, key string, value []byte, ttl time.Duration) error
	Delete(ctx context.Context, key string) error
}

type Service struct {
	repo     Repository
	cache    Cache
	cacheTTL time.Duration
	log      *slog.Logger
	now      func() time.Time
	newID    func() string
}

func New(repo Repository, cache Cache, cacheTTL time.Duration, log *slog.Logger) *Service {
	return &Service{
		repo:     repo,
		cache:    cache,
		cacheTTL: cacheTTL,
		log:      log,
		now:      func() time.Time { return time.Now().UTC() },
		newID:    uuid.NewString,
	}
}

func cacheKey(id string) string { return "order:" + id }

func (s *Service) Create(ctx context.Context, userID string, items []domain.Item) (domain.Order, error) {
	o, err := domain.NewOrder(userID, items)
	if err != nil {
		return domain.Order{}, err
	}
	o.ID = s.newID()
	o.CreatedAt = s.now()
	o.UpdatedAt = o.CreatedAt

	eventItems := make([]events.OrderItem, len(o.Items))
	for i, it := range o.Items {
		eventItems[i] = events.OrderItem{ProductID: it.ProductID, Quantity: it.Quantity, UnitPriceCents: it.UnitPriceCents}
	}
	msg, err := outboxMessage(ctx, events.TypeOrderCreated, events.OrderCreated{
		OrderID: o.ID, UserID: o.UserID, Items: eventItems, TotalCents: o.TotalCents,
	})
	if err != nil {
		return domain.Order{}, err
	}

	if err := s.repo.Create(ctx, o, msg); err != nil {
		return domain.Order{}, err
	}
	return o, nil
}

// Get is cache-aside: it tries the cache first, then the database, and fills the cache.
// Ownership is always checked against the user id, including on a cache hit.
func (s *Service) Get(ctx context.Context, id, userID string) (domain.Order, error) {
	if raw, ok, err := s.cache.Get(ctx, cacheKey(id)); err != nil {
		s.log.Warn("cache get failed", "key", cacheKey(id), "err", err)
	} else if ok {
		var o domain.Order
		if err := json.Unmarshal(raw, &o); err != nil {
			s.log.Warn("cache entry is corrupt, ignoring", "key", cacheKey(id), "err", err)
		} else {
			if o.UserID != userID {
				return domain.Order{}, domain.ErrNotFound
			}
			return o, nil
		}
	}

	o, err := s.repo.Get(ctx, id, userID)
	if err != nil {
		return domain.Order{}, err
	}
	s.fillCache(ctx, o)
	return o, nil
}

func (s *Service) List(ctx context.Context, userID string, limit, offset int) ([]domain.Order, error) {
	if limit <= 0 {
		limit = DefaultListLimit
	}
	if limit > MaxListLimit {
		limit = MaxListLimit
	}
	if offset < 0 {
		offset = 0
	}
	return s.repo.List(ctx, userID, limit, offset)
}

func (s *Service) Cancel(ctx context.Context, id, userID string) (domain.Order, error) {
	current, err := s.repo.Get(ctx, id, userID)
	if err != nil {
		return domain.Order{}, err
	}
	from := current.Status
	if err := current.Cancel(); err != nil {
		return domain.Order{}, err
	}

	msg, err := outboxMessage(ctx, events.TypeOrderCancelled, events.OrderCancelled{OrderID: id, UserID: userID})
	if err != nil {
		return domain.Order{}, err
	}

	o, err := s.repo.UpdateStatus(ctx, id, userID, from, current.Status, s.now(), msg)
	if err != nil {
		return domain.Order{}, err
	}

	// Invalidate after the write so readers cannot re-fill the cache with the old status.
	if err := s.cache.Delete(ctx, cacheKey(id)); err != nil {
		s.log.Warn("cache delete failed", "key", cacheKey(id), "err", err)
	}
	return o, nil
}

// outboxMessage builds the event for the outbox. The correlation id comes from ctx.
func outboxMessage(ctx context.Context, eventType string, data any) (outbox.Message, error) {
	env, err := events.New(ctx, eventType, eventSource, data)
	if err != nil {
		return outbox.Message{}, err
	}
	body, err := env.Encode()
	if err != nil {
		return outbox.Message{}, err
	}
	return outbox.Message{ID: env.ID, Topic: events.TopicOrderEvents, Type: env.Type, Body: body}, nil
}

func (s *Service) fillCache(ctx context.Context, o domain.Order) {
	raw, err := json.Marshal(o)
	if err != nil {
		s.log.Warn("cache marshal failed", "id", o.ID, "err", err)
		return
	}
	if err := s.cache.Set(ctx, cacheKey(o.ID), raw, s.cacheTTL); err != nil {
		s.log.Warn("cache set failed", "key", cacheKey(o.ID), "err", err)
	}
}
