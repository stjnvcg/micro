//go:build integration

package store

import (
	"context"
	"errors"
	"os"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"micro.local/pkg/outbox"
	"micro.local/services/order/internal/domain"
)

// These tests need a real Postgres: set TEST_DATABASE_URL (e.g. the compose
// `orders` database) and run with `-tags integration`.
func newTestStore(t *testing.T) *Postgres {
	t.Helper()
	url := os.Getenv("TEST_DATABASE_URL")
	if url == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}
	if err := Migrate(url); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	// Migrating twice must be a no-op.
	if err := Migrate(url); err != nil {
		t.Fatalf("second migrate: %v", err)
	}

	pool, err := pgxpool.New(context.Background(), url)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	return NewPostgres(pool)
}

// newOrder uses a unique user per test so runs never collide on shared data.
func newOrder(t *testing.T, userID string, createdAt time.Time, items ...domain.Item) domain.Order {
	t.Helper()
	o, err := domain.NewOrder(userID, items)
	if err != nil {
		t.Fatal(err)
	}
	o.ID = uuid.NewString()
	o.CreatedAt = createdAt.UTC().Truncate(time.Microsecond)
	o.UpdatedAt = o.CreatedAt
	return o
}

// testTopic keeps these rows away from the real order-events topic if a relay is running.
const testTopic = "store-test-events"

func newMsg(eventType string) outbox.Message {
	return outbox.Message{ID: uuid.NewString(), Topic: testTopic, Type: eventType, Body: []byte(`{"id":"x"}`)}
}

// outboxRow reads one outbox row; found is false when it does not exist.
func outboxRow(t *testing.T, s *Postgres, id string) (published bool, found bool) {
	t.Helper()
	var at *time.Time
	err := s.pool.QueryRow(context.Background(), `SELECT published_at FROM outbox WHERE id = $1`, id).Scan(&at)
	if err != nil {
		return false, false
	}
	return at != nil, true
}

func TestCreateAndGet(t *testing.T) {
	s, ctx := newTestStore(t), context.Background()
	user := uuid.NewString()
	o := newOrder(t, user, time.Now(),
		domain.Item{ProductID: "b", Quantity: 1, UnitPriceCents: 100},
		domain.Item{ProductID: "a", Quantity: 2, UnitPriceCents: 250},
	)

	if err := s.Create(ctx, o, newMsg("order.created")); err != nil {
		t.Fatal(err)
	}

	got, err := s.Get(ctx, o.ID, user)
	if err != nil {
		t.Fatal(err)
	}
	if got.ID != o.ID || got.Status != domain.StatusPending || got.TotalCents != 600 {
		t.Fatalf("unexpected order: %+v", got)
	}
	if !got.CreatedAt.Equal(o.CreatedAt) {
		t.Errorf("created_at = %v, want %v", got.CreatedAt, o.CreatedAt)
	}
	if len(got.Items) != 2 || got.Items[0].ProductID != "b" || got.Items[1].ProductID != "a" {
		t.Fatalf("items must keep insertion order, got %+v", got.Items)
	}
}

func TestGetOtherUsersOrder(t *testing.T) {
	s, ctx := newTestStore(t), context.Background()
	o := newOrder(t, uuid.NewString(), time.Now(), domain.Item{ProductID: "p", Quantity: 1, UnitPriceCents: 1})
	if err := s.Create(ctx, o, newMsg("order.created")); err != nil {
		t.Fatal(err)
	}

	if _, err := s.Get(ctx, o.ID, uuid.NewString()); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("want ErrNotFound, got %v", err)
	}
	if _, err := s.Get(ctx, uuid.NewString(), o.UserID); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("unknown id: want ErrNotFound, got %v", err)
	}
}

func TestListNewestFirstWithPaging(t *testing.T) {
	s, ctx := newTestStore(t), context.Background()
	user := uuid.NewString()
	base := time.Now().Add(-time.Hour)

	var ids []string
	for i := 0; i < 3; i++ {
		o := newOrder(t, user, base.Add(time.Duration(i)*time.Minute),
			domain.Item{ProductID: "p", Quantity: i + 1, UnitPriceCents: 10})
		if err := s.Create(ctx, o, newMsg("order.created")); err != nil {
			t.Fatal(err)
		}
		ids = append(ids, o.ID)
	}
	// Another user's order must never show up.
	other := newOrder(t, uuid.NewString(), base, domain.Item{ProductID: "p", Quantity: 1, UnitPriceCents: 1})
	if err := s.Create(ctx, other, newMsg("order.created")); err != nil {
		t.Fatal(err)
	}

	all, err := s.List(ctx, user, 10, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(all) != 3 || all[0].ID != ids[2] || all[2].ID != ids[0] {
		t.Fatalf("want newest first %v, got %+v", []string{ids[2], ids[1], ids[0]}, all)
	}
	for _, o := range all {
		if len(o.Items) != 1 {
			t.Errorf("order %s has %d items, want 1", o.ID, len(o.Items))
		}
	}

	page, err := s.List(ctx, user, 1, 1)
	if err != nil || len(page) != 1 || page[0].ID != ids[1] {
		t.Fatalf("page 2 = %+v, err %v; want order %s", page, err, ids[1])
	}

	none, err := s.List(ctx, uuid.NewString(), 10, 0)
	if err != nil || len(none) != 0 {
		t.Fatalf("unknown user: got %+v, err %v", none, err)
	}
}

func TestUpdateStatus(t *testing.T) {
	s, ctx := newTestStore(t), context.Background()
	user := uuid.NewString()
	o := newOrder(t, user, time.Now(), domain.Item{ProductID: "p", Quantity: 1, UnitPriceCents: 5})
	if err := s.Create(ctx, o, newMsg("order.created")); err != nil {
		t.Fatal(err)
	}
	at := time.Now().UTC().Add(time.Minute).Truncate(time.Microsecond)
	pending, cancelled, confirmed := domain.StatusPending, domain.StatusCancelled, domain.StatusConfirmed

	if _, err := s.UpdateStatus(ctx, o.ID, uuid.NewString(), pending, cancelled, at, newMsg("order.cancelled")); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("other user: want ErrNotFound, got %v", err)
	}
	if _, err := s.UpdateStatus(ctx, uuid.NewString(), user, pending, cancelled, at, newMsg("order.cancelled")); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("unknown id: want ErrNotFound, got %v", err)
	}
	if _, err := s.UpdateStatus(ctx, o.ID, user, confirmed, cancelled, at, newMsg("order.cancelled")); !errors.Is(err, domain.ErrInvalidStatus) {
		t.Fatalf("wrong current status: want ErrInvalidStatus, got %v", err)
	}

	got, err := s.UpdateStatus(ctx, o.ID, user, pending, cancelled, at, newMsg("order.cancelled"))
	if err != nil {
		t.Fatal(err)
	}
	if got.Status != cancelled || !got.UpdatedAt.Equal(at) || len(got.Items) != 1 {
		t.Fatalf("unexpected result: %+v", got)
	}

	// The transition is compare-and-set, so a second identical call must fail.
	if _, err := s.UpdateStatus(ctx, o.ID, user, pending, cancelled, at, newMsg("order.cancelled")); !errors.Is(err, domain.ErrInvalidStatus) {
		t.Fatalf("repeat: want ErrInvalidStatus, got %v", err)
	}
}

func TestCreateWritesOutboxInSameTransaction(t *testing.T) {
	s, ctx := newTestStore(t), context.Background()
	o := newOrder(t, uuid.NewString(), time.Now(), domain.Item{ProductID: "p", Quantity: 1, UnitPriceCents: 1})
	msg := newMsg("order.created")

	if err := s.Create(ctx, o, msg); err != nil {
		t.Fatal(err)
	}
	if published, found := outboxRow(t, s, msg.ID); !found || published {
		t.Fatalf("outbox row found=%v published=%v, want an unpublished row", found, published)
	}

	// A failing outbox insert (duplicate event id) must roll the whole order back.
	o2 := newOrder(t, uuid.NewString(), time.Now(), domain.Item{ProductID: "p", Quantity: 1, UnitPriceCents: 1})
	if err := s.Create(ctx, o2, msg); err == nil {
		t.Fatal("expected an error for a duplicate event id")
	}
	if _, err := s.Get(ctx, o2.ID, o2.UserID); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("order was stored although its event could not be: %v", err)
	}
}

func TestUpdateStatusWritesOutboxOnlyOnSuccess(t *testing.T) {
	s, ctx := newTestStore(t), context.Background()
	user := uuid.NewString()
	o := newOrder(t, user, time.Now(), domain.Item{ProductID: "p", Quantity: 1, UnitPriceCents: 1})
	if err := s.Create(ctx, o, newMsg("order.created")); err != nil {
		t.Fatal(err)
	}
	at := time.Now().UTC()

	rejected := newMsg("order.cancelled")
	if _, err := s.UpdateStatus(ctx, o.ID, user, domain.StatusConfirmed, domain.StatusCancelled, at, rejected); err == nil {
		t.Fatal("expected an error")
	}
	if _, found := outboxRow(t, s, rejected.ID); found {
		t.Fatal("a rejected transition left an event in the outbox")
	}

	accepted := newMsg("order.cancelled")
	if _, err := s.UpdateStatus(ctx, o.ID, user, domain.StatusPending, domain.StatusCancelled, at, accepted); err != nil {
		t.Fatal(err)
	}
	if _, found := outboxRow(t, s, accepted.ID); !found {
		t.Fatal("a successful transition did not write its event")
	}
}

func TestTransitionIgnoresOwnerAndIsCompareAndSet(t *testing.T) {
	s, ctx := newTestStore(t), context.Background()
	user := uuid.NewString()
	o := newOrder(t, user, time.Now(), domain.Item{ProductID: "p", Quantity: 1, UnitPriceCents: 1})
	if err := s.Create(ctx, o, newMsg("order.created")); err != nil {
		t.Fatal(err)
	}
	at := time.Now().UTC().Truncate(time.Microsecond)

	// The event builder sees the updated order, including its owner.
	var seenUser string
	msg := newMsg("order.confirmed")
	got, err := s.Transition(ctx, o.ID, domain.StatusPending, domain.StatusConfirmed, at, func(u domain.Order) (outbox.Message, error) {
		seenUser = u.UserID
		return msg, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if got.Status != domain.StatusConfirmed || len(got.Items) != 1 || seenUser != user {
		t.Fatalf("unexpected result %+v (builder saw user %q)", got, seenUser)
	}
	if _, found := outboxRow(t, s, msg.ID); !found {
		t.Fatal("the event was not stored with the transition")
	}

	// A second attempt finds the order settled: no change, no event.
	again := newMsg("order.confirmed")
	build := func(domain.Order) (outbox.Message, error) { return again, nil }
	if _, err := s.Transition(ctx, o.ID, domain.StatusPending, domain.StatusRejected, at, build); !errors.Is(err, domain.ErrInvalidStatus) {
		t.Fatalf("want ErrInvalidStatus, got %v", err)
	}
	if _, found := outboxRow(t, s, again.ID); found {
		t.Fatal("a rejected transition stored an event")
	}
	if _, err := s.Transition(ctx, uuid.NewString(), domain.StatusPending, domain.StatusRejected, at, build); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("unknown order: want ErrNotFound, got %v", err)
	}

	// If the event cannot be built, the status change is rolled back.
	o2 := newOrder(t, user, time.Now(), domain.Item{ProductID: "p", Quantity: 1, UnitPriceCents: 1})
	if err := s.Create(ctx, o2, newMsg("order.created")); err != nil {
		t.Fatal(err)
	}
	failing := func(domain.Order) (outbox.Message, error) { return outbox.Message{}, errors.New("cannot build") }
	if _, err := s.Transition(ctx, o2.ID, domain.StatusPending, domain.StatusConfirmed, at, failing); err == nil {
		t.Fatal("expected an error")
	}
	if cur, _ := s.Get(ctx, o2.ID, user); cur.Status != domain.StatusPending {
		t.Fatalf("status = %s; a failed event build must leave the order PENDING", cur.Status)
	}
}
