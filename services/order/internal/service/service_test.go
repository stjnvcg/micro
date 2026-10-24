package service

import (
	"context"
	"errors"
	"log/slog"
	"sort"
	"testing"
	"time"

	"micro.local/pkg/events"
	"micro.local/pkg/outbox"
	"micro.local/services/order/internal/domain"
)

type fakeRepo struct {
	orders        map[string]domain.Order
	outbox        []outbox.Message
	gets          int
	failGet       error
	transitionErr error
}

func newFakeRepo() *fakeRepo { return &fakeRepo{orders: map[string]domain.Order{}} }

func (r *fakeRepo) Create(_ context.Context, o domain.Order, msg outbox.Message) error {
	r.orders[o.ID] = o
	r.outbox = append(r.outbox, msg)
	return nil
}

func (r *fakeRepo) Get(_ context.Context, id, userID string) (domain.Order, error) {
	r.gets++
	if r.failGet != nil {
		return domain.Order{}, r.failGet
	}
	o, ok := r.orders[id]
	if !ok || o.UserID != userID {
		return domain.Order{}, domain.ErrNotFound
	}
	return o, nil
}

func (r *fakeRepo) List(_ context.Context, userID string, limit, offset int) ([]domain.Order, error) {
	var out []domain.Order
	for _, o := range r.orders {
		if o.UserID == userID {
			out = append(out, o)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	if offset > len(out) {
		offset = len(out)
	}
	out = out[offset:]
	if limit < len(out) {
		out = out[:limit]
	}
	return out, nil
}

func (r *fakeRepo) Transition(_ context.Context, id string, from, to domain.Status, at time.Time, event func(domain.Order) (outbox.Message, error)) (domain.Order, error) {
	if r.transitionErr != nil {
		return domain.Order{}, r.transitionErr
	}
	o, ok := r.orders[id]
	if !ok {
		return domain.Order{}, domain.ErrNotFound
	}
	if o.Status != from {
		return domain.Order{}, domain.ErrInvalidStatus
	}
	o.Status = to
	o.UpdatedAt = at
	msg, err := event(o)
	if err != nil {
		return domain.Order{}, err
	}
	r.orders[id] = o
	r.outbox = append(r.outbox, msg)
	return o, nil
}

func (r *fakeRepo) UpdateStatus(_ context.Context, id, userID string, from, to domain.Status, at time.Time, msg outbox.Message) (domain.Order, error) {
	o, ok := r.orders[id]
	if !ok || o.UserID != userID {
		return domain.Order{}, domain.ErrNotFound
	}
	if o.Status != from {
		return domain.Order{}, domain.ErrInvalidStatus
	}
	o.Status = to
	o.UpdatedAt = at
	r.orders[id] = o
	r.outbox = append(r.outbox, msg) // only when the change happened, like the real transaction
	return o, nil
}

type fakeCache struct {
	data    map[string][]byte
	sets    int
	deletes int
	failAll error
}

func newFakeCache() *fakeCache { return &fakeCache{data: map[string][]byte{}} }

func (c *fakeCache) Get(_ context.Context, key string) ([]byte, bool, error) {
	if c.failAll != nil {
		return nil, false, c.failAll
	}
	v, ok := c.data[key]
	return v, ok, nil
}

func (c *fakeCache) Set(_ context.Context, key string, v []byte, _ time.Duration) error {
	if c.failAll != nil {
		return c.failAll
	}
	c.sets++
	c.data[key] = v
	return nil
}

func (c *fakeCache) Delete(_ context.Context, key string) error {
	if c.failAll != nil {
		return c.failAll
	}
	c.deletes++
	delete(c.data, key)
	return nil
}

func newTestService(repo *fakeRepo, cache *fakeCache) *Service {
	s := New(repo, cache, time.Minute, slog.New(slog.DiscardHandler))
	n := 0
	s.newID = func() string { n++; return string(rune('a' + n - 1)) }
	s.now = func() time.Time { return time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC) }
	return s
}

var items = []domain.Item{{ProductID: "p1", Quantity: 2, UnitPriceCents: 500}}

func TestCreate(t *testing.T) {
	repo, cache := newFakeRepo(), newFakeCache()
	s := newTestService(repo, cache)

	o, err := s.Create(context.Background(), "u1", items)
	if err != nil {
		t.Fatal(err)
	}
	if o.ID == "" || o.Status != domain.StatusPending || o.TotalCents != 1000 {
		t.Fatalf("unexpected order: %+v", o)
	}
	if _, ok := repo.orders[o.ID]; !ok {
		t.Fatal("order was not stored")
	}
}

func decodeOutbox(t *testing.T, m outbox.Message) events.Envelope {
	t.Helper()
	if m.Topic != events.TopicOrderEvents {
		t.Errorf("topic = %q, want %q", m.Topic, events.TopicOrderEvents)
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

func TestCreateQueuesOrderCreatedEvent(t *testing.T) {
	repo := newFakeRepo()
	s := newTestService(repo, newFakeCache())
	ctx := events.WithCorrelationID(context.Background(), "corr-42")

	o, err := s.Create(ctx, "u1", items)
	if err != nil {
		t.Fatal(err)
	}
	if len(repo.outbox) != 1 {
		t.Fatalf("outbox has %d events, want 1", len(repo.outbox))
	}

	env := decodeOutbox(t, repo.outbox[0])
	if env.Type != events.TypeOrderCreated || env.Source != "order-service" || env.CorrelationID != "corr-42" {
		t.Fatalf("unexpected envelope: %+v", env)
	}
	var data events.OrderCreated
	if err := env.DataAs(&data); err != nil {
		t.Fatal(err)
	}
	if data.OrderID != o.ID || data.UserID != "u1" || data.TotalCents != 1000 ||
		len(data.Items) != 1 || data.Items[0].ProductID != "p1" || data.Items[0].Quantity != 2 {
		t.Fatalf("unexpected payload: %+v", data)
	}
}

func TestInvalidOrderQueuesNoEvent(t *testing.T) {
	repo := newFakeRepo()
	s := newTestService(repo, newFakeCache())
	if _, err := s.Create(context.Background(), "u1", nil); err == nil {
		t.Fatal("expected an error")
	}
	if len(repo.outbox) != 0 {
		t.Fatalf("outbox has %d events for a rejected order, want 0", len(repo.outbox))
	}
}

func TestCancelQueuesOrderCancelledEventOnlyOnSuccess(t *testing.T) {
	repo := newFakeRepo()
	s := newTestService(repo, newFakeCache())
	ctx := context.Background()
	o, _ := s.Create(ctx, "u1", items)

	if _, err := s.Cancel(ctx, o.ID, "u2"); err == nil { // someone else's order
		t.Fatal("expected an error")
	}
	if len(repo.outbox) != 1 {
		t.Fatalf("a rejected cancel queued an event: outbox has %d", len(repo.outbox))
	}

	if _, err := s.Cancel(ctx, o.ID, "u1"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Cancel(ctx, o.ID, "u1"); err == nil { // already cancelled
		t.Fatal("expected an error")
	}
	if len(repo.outbox) != 2 {
		t.Fatalf("outbox has %d events, want 2 (created + one cancelled)", len(repo.outbox))
	}

	env := decodeOutbox(t, repo.outbox[1])
	var data events.OrderCancelled
	if err := env.DataAs(&data); err != nil {
		t.Fatal(err)
	}
	if env.Type != events.TypeOrderCancelled || data.OrderID != o.ID || data.UserID != "u1" {
		t.Fatalf("unexpected event: %+v %+v", env, data)
	}
}

func TestCreateInvalid(t *testing.T) {
	s := newTestService(newFakeRepo(), newFakeCache())
	if _, err := s.Create(context.Background(), "u1", nil); !errors.Is(err, domain.ErrInvalidOrder) {
		t.Fatalf("want ErrInvalidOrder, got %v", err)
	}
}

func TestGetCacheAside(t *testing.T) {
	repo, cache := newFakeRepo(), newFakeCache()
	s := newTestService(repo, cache)
	ctx := context.Background()
	o, _ := s.Create(ctx, "u1", items)

	// First read: miss -> database -> fills the cache.
	if _, err := s.Get(ctx, o.ID, "u1"); err != nil {
		t.Fatal(err)
	}
	if repo.gets != 1 || cache.sets != 1 {
		t.Fatalf("after miss: db gets=%d cache sets=%d, want 1 and 1", repo.gets, cache.sets)
	}

	// Second read: served from the cache, no database access.
	got, err := s.Get(ctx, o.ID, "u1")
	if err != nil {
		t.Fatal(err)
	}
	if repo.gets != 1 {
		t.Fatalf("db gets=%d, want 1 (cache hit)", repo.gets)
	}
	if got.ID != o.ID || got.TotalCents != 1000 {
		t.Fatalf("cached order differs: %+v", got)
	}
}

func TestGetCacheHitChecksOwnership(t *testing.T) {
	repo, cache := newFakeRepo(), newFakeCache()
	s := newTestService(repo, cache)
	ctx := context.Background()
	o, _ := s.Create(ctx, "u1", items)
	if _, err := s.Get(ctx, o.ID, "u1"); err != nil { // warm the cache
		t.Fatal(err)
	}

	if _, err := s.Get(ctx, o.ID, "u2"); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("other user on cache hit: want ErrNotFound, got %v", err)
	}
}

func TestGetOtherUsersOrderIsNotFound(t *testing.T) {
	s := newTestService(newFakeRepo(), newFakeCache())
	ctx := context.Background()
	o, _ := s.Create(ctx, "u1", items)

	if _, err := s.Get(ctx, o.ID, "u2"); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("want ErrNotFound, got %v", err)
	}
}

func TestGetSurvivesCacheFailure(t *testing.T) {
	repo, cache := newFakeRepo(), newFakeCache()
	s := newTestService(repo, cache)
	ctx := context.Background()
	o, _ := s.Create(ctx, "u1", items)

	cache.failAll = errors.New("redis down")
	got, err := s.Get(ctx, o.ID, "u1")
	if err != nil {
		t.Fatalf("a cache outage must not fail reads: %v", err)
	}
	if got.ID != o.ID {
		t.Fatalf("wrong order: %+v", got)
	}
}

func TestGetIgnoresCorruptCacheEntry(t *testing.T) {
	repo, cache := newFakeRepo(), newFakeCache()
	s := newTestService(repo, cache)
	ctx := context.Background()
	o, _ := s.Create(ctx, "u1", items)
	cache.data[cacheKey(o.ID)] = []byte("{not json")

	got, err := s.Get(ctx, o.ID, "u1")
	if err != nil || got.ID != o.ID {
		t.Fatalf("want fallback to database, got %+v, %v", got, err)
	}
}

func TestCancelInvalidatesCache(t *testing.T) {
	repo, cache := newFakeRepo(), newFakeCache()
	s := newTestService(repo, cache)
	ctx := context.Background()
	o, _ := s.Create(ctx, "u1", items)
	if _, err := s.Get(ctx, o.ID, "u1"); err != nil { // warm the cache
		t.Fatal(err)
	}

	cancelled, err := s.Cancel(ctx, o.ID, "u1")
	if err != nil {
		t.Fatal(err)
	}
	if cancelled.Status != domain.StatusCancelled {
		t.Fatalf("status = %s, want CANCELLED", cancelled.Status)
	}
	if cache.deletes != 1 {
		t.Fatalf("cache deletes=%d, want 1", cache.deletes)
	}

	got, err := s.Get(ctx, o.ID, "u1")
	if err != nil || got.Status != domain.StatusCancelled {
		t.Fatalf("read after cancel must see CANCELLED, got %+v, %v", got, err)
	}
}

func TestCancelTwiceFails(t *testing.T) {
	s := newTestService(newFakeRepo(), newFakeCache())
	ctx := context.Background()
	o, _ := s.Create(ctx, "u1", items)
	if _, err := s.Cancel(ctx, o.ID, "u1"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Cancel(ctx, o.ID, "u1"); !errors.Is(err, domain.ErrInvalidStatus) {
		t.Fatalf("want ErrInvalidStatus, got %v", err)
	}
}

func TestCancelOtherUsersOrder(t *testing.T) {
	s := newTestService(newFakeRepo(), newFakeCache())
	ctx := context.Background()
	o, _ := s.Create(ctx, "u1", items)
	if _, err := s.Cancel(ctx, o.ID, "u2"); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("want ErrNotFound, got %v", err)
	}
}

func TestListClampsPaging(t *testing.T) {
	repo := newFakeRepo()
	s := newTestService(repo, newFakeCache())
	ctx := context.Background()
	for i := 0; i < 3; i++ {
		if _, err := s.Create(ctx, "u1", items); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.Create(ctx, "u2", items); err != nil {
		t.Fatal(err)
	}

	all, err := s.List(ctx, "u1", 0, -5) // defaults applied
	if err != nil || len(all) != 3 {
		t.Fatalf("got %d orders, err %v; want 3 for u1 only", len(all), err)
	}
	page, _ := s.List(ctx, "u1", 2, 1)
	if len(page) != 2 {
		t.Fatalf("page size = %d, want 2", len(page))
	}
}
