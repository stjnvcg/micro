//go:build integration

package outbox

import (
	"context"
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Needs Postgres: set TEST_DATABASE_URL and run with `-tags integration`.
//
// Each test gets a schema of its own, dropped afterwards. The outbox table must not be created in
// the public schema: the database belongs to a service whose migrations create that table, and a
// table that already exists makes them fail on a fresh database.
func newTestStore(t *testing.T) (*PGStore, *pgxpool.Pool) {
	t.Helper()
	url := os.Getenv("TEST_DATABASE_URL")
	if url == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}
	ctx := context.Background()

	admin, err := pgxpool.New(ctx, url)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(admin.Close)

	schema := "outbox_test_" + strings.ReplaceAll(uuid.NewString()[:8], "-", "")
	if _, err := admin.Exec(ctx, "CREATE SCHEMA "+schema); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = admin.Exec(context.Background(), "DROP SCHEMA "+schema+" CASCADE") })

	cfg, err := pgxpool.ParseConfig(url)
	if err != nil {
		t.Fatal(err)
	}
	cfg.ConnConfig.RuntimeParams["search_path"] = schema // the unqualified table name resolves here
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)

	if _, err := pool.Exec(context.Background(), Schema); err != nil {
		t.Fatalf("create schema: %v", err)
	}
	if _, err := pool.Exec(context.Background(), Schema); err != nil {
		t.Fatalf("schema must be re-runnable: %v", err)
	}
	return NewPGStore(pool), pool
}

// testTopic keeps these rows away from real topics if a relay happens to be running.
const testTopic = "outbox-test-events"

func newMsg() Message {
	return Message{ID: uuid.NewString(), Topic: testTopic, Type: "test.event", Body: []byte(`{"id":"x"}`)}
}

func insert(t *testing.T, pool *pgxpool.Pool, m Message) {
	t.Helper()
	if err := Insert(context.Background(), pool, m); err != nil {
		t.Fatal(err)
	}
}

// state reports whether a row exists and whether it is published.
func state(t *testing.T, pool *pgxpool.Pool, id string) (found, published bool) {
	t.Helper()
	var at *time.Time
	if err := pool.QueryRow(context.Background(), `SELECT published_at FROM outbox WHERE id = $1`, id).Scan(&at); err != nil {
		return false, false
	}
	return true, at != nil
}

func drain(t *testing.T, s *PGStore) {
	t.Helper()
	for {
		n, err := s.Dispatch(context.Background(), 100, func(context.Context, Message) error { return nil })
		if err != nil {
			t.Fatal(err)
		}
		if n == 0 {
			return
		}
	}
}

func TestInsertRejectsDuplicateIDs(t *testing.T) {
	_, pool := newTestStore(t)
	m := newMsg()
	insert(t, pool, m)
	if err := Insert(context.Background(), pool, m); err == nil {
		t.Fatal("a duplicate event id must be rejected")
	}
}

func TestInsertIsRolledBackWithItsTransaction(t *testing.T) {
	_, pool := newTestStore(t)
	ctx := context.Background()
	m := newMsg()

	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := Insert(ctx, tx, m); err != nil {
		t.Fatal(err)
	}
	if err := tx.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	if found, _ := state(t, pool, m.ID); found {
		t.Fatal("an event survived the rollback of the transaction that created it")
	}
}

func TestDispatch(t *testing.T) {
	s, pool := newTestStore(t)
	ctx := context.Background()
	drain(t, s)

	msgs := []Message{newMsg(), newMsg(), newMsg()}
	for _, m := range msgs {
		insert(t, pool, m)
		time.Sleep(2 * time.Millisecond) // distinct created_at keeps the order observable
	}

	// A publish failure on the 2nd event: the 1st is kept as published, the rest stay pending.
	calls := 0
	n, err := s.Dispatch(ctx, 10, func(context.Context, Message) error {
		calls++
		if calls == 2 {
			return errors.New("sns down")
		}
		return nil
	})
	if err == nil || n != 1 {
		t.Fatalf("dispatch = %d, %v; want 1 and an error", n, err)
	}
	if _, p := state(t, pool, msgs[0].ID); !p {
		t.Error("first event should be marked published")
	}
	if _, p := state(t, pool, msgs[1].ID); p {
		t.Error("failed event must stay pending")
	}

	// The next run sends the remaining two, in creation order, with the stored content.
	var got []Message
	n, err = s.Dispatch(ctx, 10, func(_ context.Context, m Message) error {
		got = append(got, m)
		return nil
	})
	if err != nil || n != 2 {
		t.Fatalf("second dispatch = %d, %v; want 2, nil", n, err)
	}
	if got[0].ID != msgs[1].ID || got[1].ID != msgs[2].ID || got[0].Topic != testTopic ||
		got[0].Type != "test.event" || string(got[0].Body) != `{"id":"x"}` {
		t.Fatalf("unexpected dispatched messages: %+v", got)
	}

	if n, err := s.Dispatch(ctx, 10, func(context.Context, Message) error { return nil }); err != nil || n != 0 {
		t.Fatalf("outbox should be empty now, got %d, %v", n, err)
	}
}

func TestDispatchRespectsLimit(t *testing.T) {
	s, pool := newTestStore(t)
	drain(t, s)
	for i := 0; i < 3; i++ {
		insert(t, pool, newMsg())
	}
	n, err := s.Dispatch(context.Background(), 2, func(context.Context, Message) error { return nil })
	if err != nil || n != 2 {
		t.Fatalf("dispatch = %d, %v; want 2, nil", n, err)
	}
}

func TestPurge(t *testing.T) {
	s, pool := newTestStore(t)
	ctx := context.Background()
	drain(t, s)

	published, pending := newMsg(), newMsg()
	insert(t, pool, published)
	if _, err := s.Dispatch(ctx, 10, func(context.Context, Message) error { return nil }); err != nil {
		t.Fatal(err)
	}
	insert(t, pool, pending)

	if _, err := s.Purge(ctx, time.Now().Add(-time.Hour)); err != nil {
		t.Fatal(err)
	}
	if found, _ := state(t, pool, published.ID); !found {
		t.Error("recently published rows must be kept")
	}

	if _, err := s.Purge(ctx, time.Now().Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	if found, _ := state(t, pool, published.ID); found {
		t.Error("old published rows must be purged")
	}
	if found, _ := state(t, pool, pending.ID); !found {
		t.Error("unpublished rows must never be purged")
	}
}
