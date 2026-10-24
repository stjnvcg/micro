//go:build integration

package store

import (
	"context"
	"errors"
	"os"
	"sync"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"micro.local/pkg/events"
	"micro.local/pkg/outbox"
	"micro.local/services/inventory/internal/domain"
)

// These tests need a real Postgres: set TEST_INVENTORY_DATABASE_URL (the compose
// `inventory` database) and run with `-tags integration`.
func newTestStore(t *testing.T) *Postgres {
	t.Helper()
	url := os.Getenv("TEST_INVENTORY_DATABASE_URL")
	if url == "" {
		t.Skip("TEST_INVENTORY_DATABASE_URL not set")
	}
	if err := Migrate(url); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	if err := Migrate(url); err != nil {
		t.Fatalf("second migrate must be a no-op: %v", err)
	}
	pool, err := pgxpool.New(context.Background(), url)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	return NewPostgres(pool)
}

// Unique ids per test keep runs from colliding on the shared database.
func uid() string { return uuid.NewString() }

func eventMsg(eventType string) outbox.Message {
	id := uid()
	return outbox.Message{ID: id, Topic: "inventory-test-events", Type: eventType, Body: []byte(`{"id":"` + id + `"}`)}
}

// reserve is Reserve with a builder that records which result it was asked to publish.
func reserve(t *testing.T, s *Postgres, eventID, orderID string, items ...domain.Item) (domain.ReserveResult, *outbox.Message) {
	t.Helper()
	var built *outbox.Message
	res, err := s.Reserve(context.Background(), eventID, orderID, items, func(r domain.ReserveResult) (outbox.Message, error) {
		m := eventMsg(events.TypeInventoryReserved)
		if r.Outcome == domain.OutcomeRejected {
			m = eventMsg(events.TypeInventoryRejected)
		}
		built = &m
		return m, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return res, built
}

func available(t *testing.T, s *Postgres, product string) int {
	t.Helper()
	st, err := s.GetStock(context.Background(), product)
	if err != nil {
		t.Fatal(err)
	}
	return st.Available
}

func outboxCount(t *testing.T, s *Postgres, id string) int {
	t.Helper()
	var n int
	if err := s.pool.QueryRow(context.Background(), `SELECT count(*) FROM outbox WHERE id = $1`, id).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func seed(t *testing.T, s *Postgres, product string, n int) {
	t.Helper()
	if _, err := s.SetStock(context.Background(), product, n); err != nil {
		t.Fatal(err)
	}
}

func TestStockSetAndGet(t *testing.T) {
	s, ctx := newTestStore(t), context.Background()
	p := uid()

	if _, err := s.GetStock(ctx, p); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("unknown product: want ErrNotFound, got %v", err)
	}
	seed(t, s, p, 10)
	seed(t, s, p, 4) // overwrites
	if got := available(t, s, p); got != 4 {
		t.Fatalf("available = %d, want 4", got)
	}
}

func TestReserveHoldsStockAndStoresEvent(t *testing.T) {
	s, ctx := newTestStore(t), context.Background()
	a, b, order := uid(), uid(), uid()
	seed(t, s, a, 10)
	seed(t, s, b, 5)

	res, msg := reserve(t, s, uid(), order, domain.Item{ProductID: a, Quantity: 3}, domain.Item{ProductID: b, Quantity: 5})
	if res.Outcome != domain.OutcomeReserved || msg == nil {
		t.Fatalf("result %+v, event built: %v; want reserved with an event", res, msg != nil)
	}
	if available(t, s, a) != 7 || available(t, s, b) != 0 {
		t.Fatalf("stock = %d/%d, want 7/0", available(t, s, a), available(t, s, b))
	}
	if outboxCount(t, s, msg.ID) != 1 {
		t.Fatal("the answer event is not in the outbox")
	}

	r, err := s.GetReservation(ctx, order)
	if err != nil {
		t.Fatal(err)
	}
	if r.Status != domain.ReservationReserved || len(r.Items) != 2 {
		t.Fatalf("reservation = %+v", r)
	}
}

func TestInsufficientStockRejectsAllOrNothing(t *testing.T) {
	s, ctx := newTestStore(t), context.Background()
	plenty, scarce, order := uid(), uid(), uid()
	seed(t, s, plenty, 10)
	seed(t, s, scarce, 1)

	// Sorted order matters for the lock order; "plenty" and "scarce" are random, so sort explicitly.
	items := []domain.Item{{ProductID: plenty, Quantity: 4}, {ProductID: scarce, Quantity: 2}}
	if items[0].ProductID > items[1].ProductID {
		items[0], items[1] = items[1], items[0]
	}

	res, msg := reserve(t, s, uid(), order, items...)
	if res.Outcome != domain.OutcomeRejected || res.ProductID != scarce || msg == nil {
		t.Fatalf("result %+v; want rejected because of %s", res, scarce)
	}
	if msg.Type != events.TypeInventoryRejected {
		t.Errorf("event type = %s, want inventory.rejected", msg.Type)
	}
	// The product that was available must be untouched, whatever order the items came in.
	if available(t, s, plenty) != 10 || available(t, s, scarce) != 1 {
		t.Fatalf("stock = %d/%d; a rejected order must not hold anything", available(t, s, plenty), available(t, s, scarce))
	}

	r, err := s.GetReservation(ctx, order)
	if err != nil || r.Status != domain.ReservationRejected || r.Reason == "" || len(r.Items) != 0 {
		t.Fatalf("reservation = %+v, %v", r, err)
	}
}

func TestUnknownProductIsRejected(t *testing.T) {
	s := newTestStore(t)
	missing := uid()
	res, _ := reserve(t, s, uid(), uid(), domain.Item{ProductID: missing, Quantity: 1})
	if res.Outcome != domain.OutcomeRejected || res.ProductID != missing {
		t.Fatalf("result %+v; want rejected for the unknown product", res)
	}
}

func TestDuplicateEventChangesNothing(t *testing.T) {
	s := newTestStore(t)
	p, order, event := uid(), uid(), uid()
	seed(t, s, p, 10)

	if res, _ := reserve(t, s, event, order, domain.Item{ProductID: p, Quantity: 4}); res.Outcome != domain.OutcomeReserved {
		t.Fatalf("first delivery: %+v", res)
	}
	for i := 0; i < 3; i++ {
		res, msg := reserve(t, s, event, order, domain.Item{ProductID: p, Quantity: 4})
		if res.Outcome != domain.OutcomeDuplicate || msg != nil {
			t.Fatalf("redelivery %d: %+v, event built: %v", i+1, res, msg != nil)
		}
	}
	if got := available(t, s, p); got != 6 {
		t.Fatalf("available = %d, want 6 (held once, not four times)", got)
	}
}

func TestConcurrentDuplicatesHoldStockOnce(t *testing.T) {
	s := newTestStore(t)
	p, order, event := uid(), uid(), uid()
	seed(t, s, p, 10)

	var wg sync.WaitGroup
	results := make(chan domain.Outcome, 8)
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			res, _ := s.Reserve(context.Background(), event, order, []domain.Item{{ProductID: p, Quantity: 4}},
				func(domain.ReserveResult) (outbox.Message, error) { return eventMsg(events.TypeInventoryReserved), nil })
			results <- res.Outcome
		}()
	}
	wg.Wait()
	close(results)

	reserved := 0
	for o := range results {
		if o == domain.OutcomeReserved {
			reserved++
		}
	}
	if reserved != 1 || available(t, s, p) != 6 {
		t.Fatalf("reserved %d times, available %d; want exactly one reservation and 6 left", reserved, available(t, s, p))
	}
}

func TestConcurrentOrdersNeverOversell(t *testing.T) {
	s := newTestStore(t)
	p := uid()
	seed(t, s, p, 5)

	var wg sync.WaitGroup
	var mu sync.Mutex
	reserved := 0
	for i := 0; i < 12; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			res, _ := s.Reserve(context.Background(), uid(), uid(), []domain.Item{{ProductID: p, Quantity: 1}},
				func(domain.ReserveResult) (outbox.Message, error) { return eventMsg(events.TypeInventoryReserved), nil })
			if res.Outcome == domain.OutcomeReserved {
				mu.Lock()
				reserved++
				mu.Unlock()
			}
		}()
	}
	wg.Wait()
	if reserved != 5 || available(t, s, p) != 0 {
		t.Fatalf("reserved %d, available %d; want exactly 5 reserved and nothing left", reserved, available(t, s, p))
	}
}

func TestFailedEventBuildRollsBackReservation(t *testing.T) {
	s, ctx := newTestStore(t), context.Background()
	p, order := uid(), uid()
	seed(t, s, p, 10)

	_, err := s.Reserve(ctx, uid(), order, []domain.Item{{ProductID: p, Quantity: 3}},
		func(domain.ReserveResult) (outbox.Message, error) {
			return outbox.Message{}, errors.New("cannot build")
		})
	if err == nil {
		t.Fatal("expected an error")
	}
	if available(t, s, p) != 10 {
		t.Fatal("stock was held although the answer event could not be stored")
	}
	if _, err := s.GetReservation(ctx, order); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("a reservation record survived the rollback: %v", err)
	}
}

func TestReleaseReturnsHeldStockOnce(t *testing.T) {
	s, ctx := newTestStore(t), context.Background()
	p, order := uid(), uid()
	seed(t, s, p, 10)
	reserve(t, s, uid(), order, domain.Item{ProductID: p, Quantity: 4})

	cancelEvent := uid()
	if out, err := s.Release(ctx, cancelEvent, order); err != nil || out != domain.OutcomeReleased {
		t.Fatalf("release = %q, %v", out, err)
	}
	if available(t, s, p) != 10 {
		t.Fatalf("available = %d, want 10 after the release", available(t, s, p))
	}

	// Redelivery of the same event, and a second cancel event, must not give stock back again.
	if out, _ := s.Release(ctx, cancelEvent, order); out != domain.OutcomeDuplicate {
		t.Errorf("redelivery = %q, want duplicate", out)
	}
	if out, _ := s.Release(ctx, uid(), order); out != domain.OutcomeNoop {
		t.Errorf("second cancel = %q, want noop", out)
	}
	if available(t, s, p) != 10 {
		t.Fatalf("available = %d; stock was returned more than once", available(t, s, p))
	}
	if r, _ := s.GetReservation(ctx, order); r.Status != domain.ReservationReleased {
		t.Errorf("status = %s, want RELEASED", r.Status)
	}
}

func TestCancelBeforeReservationBlocksTheLateReservation(t *testing.T) {
	s, ctx := newTestStore(t), context.Background()
	p, order := uid(), uid()
	seed(t, s, p, 10)

	if out, err := s.Release(ctx, uid(), order); err != nil || out != domain.OutcomeCancelledEarly {
		t.Fatalf("early cancel = %q, %v", out, err)
	}

	// order.created arrives after order.cancelled (SQS does not guarantee order).
	res, msg := reserve(t, s, uid(), order, domain.Item{ProductID: p, Quantity: 4})
	if res.Outcome != domain.OutcomeSkipped || msg != nil {
		t.Fatalf("late reservation: %+v, event built: %v; want skipped without an answer", res, msg != nil)
	}
	if available(t, s, p) != 10 {
		t.Fatalf("available = %d; a cancelled order must not hold stock", available(t, s, p))
	}
	if r, _ := s.GetReservation(ctx, order); r.Status != domain.ReservationCancelled {
		t.Errorf("status = %s, want CANCELLED", r.Status)
	}
}

func TestCancelAfterRejectionJustMarksCancelled(t *testing.T) {
	s, ctx := newTestStore(t), context.Background()
	p, order := uid(), uid()
	seed(t, s, p, 1)
	reserve(t, s, uid(), order, domain.Item{ProductID: p, Quantity: 5}) // rejected

	if out, err := s.Release(ctx, uid(), order); err != nil || out != domain.OutcomeNoop {
		t.Fatalf("release = %q, %v", out, err)
	}
	if available(t, s, p) != 1 {
		t.Fatalf("available = %d; nothing was held, so nothing may be returned", available(t, s, p))
	}
	if r, _ := s.GetReservation(ctx, order); r.Status != domain.ReservationCancelled {
		t.Errorf("status = %s, want CANCELLED", r.Status)
	}
}
