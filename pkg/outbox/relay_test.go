package outbox

import (
	"context"
	"errors"
	"log/slog"
	"sync"
	"testing"
	"time"

	"micro.local/pkg/events"
)

type fakeStore struct {
	mu        sync.Mutex
	pending   []Message
	results   []dispatchResult // consumed one per call; afterwards behaves like a plain outbox
	dispatch  int
	purges    []time.Time
	purgeRows int64
}

type dispatchResult struct {
	n   int
	err error
}

func (s *fakeStore) Dispatch(ctx context.Context, _ int, publish func(context.Context, Message) error) (int, error) {
	s.mu.Lock()
	s.dispatch++
	var res *dispatchResult
	if len(s.results) > 0 {
		res, s.results = &s.results[0], s.results[1:]
	}
	if res != nil { // a scripted result: leave the pending events untouched
		s.mu.Unlock()
		return res.n, res.err
	}
	pending := s.pending
	s.pending = nil
	s.mu.Unlock()

	for i, m := range pending {
		if err := publish(ctx, m); err != nil {
			return i, err
		}
	}
	return len(pending), nil
}

func (s *fakeStore) Purge(_ context.Context, cutoff time.Time) (int64, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.purges = append(s.purges, cutoff)
	return s.purgeRows, nil
}

func (s *fakeStore) dispatches() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.dispatch
}

type fakePublisher struct {
	mu   sync.Mutex
	sent []sent
	err  error
}

type sent struct {
	topic string
	msg   events.Message
}

func (p *fakePublisher) Publish(_ context.Context, topic string, msg events.Message) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.err != nil {
		return p.err
	}
	p.sent = append(p.sent, sent{topic, msg})
	return nil
}

func (p *fakePublisher) count() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return len(p.sent)
}

func newRelay(s Store, p events.Publisher) *Relay {
	r := NewRelay(s, p, slog.New(slog.DiscardHandler))
	r.PollInterval = time.Millisecond
	r.MaxBackoff = 8 * time.Millisecond
	return r
}

func runFor(t *testing.T, r *Relay, until func() bool) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	done := make(chan struct{})
	go func() { r.Run(ctx); close(done) }()

	for !until() {
		if ctx.Err() != nil {
			t.Fatal("condition not reached in time")
		}
		time.Sleep(time.Millisecond)
	}
	cancel()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("Run did not stop after the context was cancelled")
	}
}

func TestFlushPublishesEachMessageToItsTopic(t *testing.T) {
	store := &fakeStore{pending: []Message{
		{ID: "1", Topic: "order-events", Type: "order.created", Body: []byte(`{"a":1}`)},
		{ID: "2", Topic: "order-events", Type: "order.cancelled", Body: []byte(`{"b":2}`)},
	}}
	pub := &fakePublisher{}

	n, err := newRelay(store, pub).Flush(context.Background())
	if err != nil || n != 2 {
		t.Fatalf("flush = %d, %v; want 2, nil", n, err)
	}
	if len(pub.sent) != 2 || pub.sent[0].topic != "order-events" ||
		pub.sent[0].msg.Type != "order.created" || string(pub.sent[1].msg.Body) != `{"b":2}` {
		t.Fatalf("unexpected publishes: %+v", pub.sent)
	}
}

func TestFlushReturnsPublisherError(t *testing.T) {
	store := &fakeStore{pending: []Message{{ID: "1", Topic: "t", Type: "x", Body: []byte(`{}`)}}}
	pub := &fakePublisher{err: errors.New("sns down")}

	n, err := newRelay(store, pub).Flush(context.Background())
	if err == nil || n != 0 {
		t.Fatalf("flush = %d, %v; want 0 and an error", n, err)
	}
}

func TestRunRecoversAfterErrors(t *testing.T) {
	store := &fakeStore{results: []dispatchResult{
		{err: errors.New("db down")},
		{err: errors.New("db down")},
	}}
	store.pending = []Message{{ID: "1", Topic: "t", Type: "x", Body: []byte(`{}`)}}
	pub := &fakePublisher{}

	runFor(t, newRelay(store, pub), func() bool { return pub.count() == 1 })
	if store.dispatches() < 3 {
		t.Fatalf("dispatched %d times, want at least 3 (2 failures, then success)", store.dispatches())
	}
}

func TestRunRepeatsImmediatelyWhileBatchesAreFull(t *testing.T) {
	store := &fakeStore{results: []dispatchResult{{n: 5}, {n: 5}, {n: 5}, {n: 0}}}
	r := newRelay(store, &fakePublisher{})
	r.PollInterval = time.Hour // would hang the test if the relay waited between full batches
	r.BatchSize = 5

	runFor(t, r, func() bool { return store.dispatches() >= 4 })
}

func TestBackoffDoublesAndIsCapped(t *testing.T) {
	r := NewRelay(&fakeStore{}, &fakePublisher{}, slog.New(slog.DiscardHandler))
	r.PollInterval = time.Second
	r.MaxBackoff = 10 * time.Second

	want := []time.Duration{time.Second, 2 * time.Second, 4 * time.Second, 8 * time.Second, 10 * time.Second, 10 * time.Second}
	for i, w := range want {
		r.consecutiveFail = i + 1
		if got := r.backoff(); got != w {
			t.Errorf("after %d failures: backoff = %v, want %v", i+1, got, w)
		}
	}
}

func TestPurgeRunsOncePerInterval(t *testing.T) {
	now := time.Date(2026, 1, 10, 12, 0, 0, 0, time.UTC)
	store := &fakeStore{}
	r := newRelay(store, &fakePublisher{})
	r.now = func() time.Time { return now }
	r.Retention = 7 * 24 * time.Hour
	r.PurgeEvery = time.Hour

	runFor(t, r, func() bool { return store.dispatches() >= 5 })

	store.mu.Lock()
	defer store.mu.Unlock()
	if len(store.purges) != 1 {
		t.Fatalf("purged %d times, want exactly once (clock did not advance)", len(store.purges))
	}
	if want := now.Add(-7 * 24 * time.Hour); !store.purges[0].Equal(want) {
		t.Errorf("cutoff = %v, want %v", store.purges[0], want)
	}
}
