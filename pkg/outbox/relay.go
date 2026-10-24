package outbox

import (
	"context"
	"log/slog"
	"time"

	"micro.local/pkg/events"
)

type Relay struct {
	store     Store
	publisher events.Publisher
	log       *slog.Logger

	BatchSize      int
	PollInterval   time.Duration
	PublishTimeout time.Duration
	MaxBackoff     time.Duration
	Retention      time.Duration
	PurgeEvery     time.Duration

	now             func() time.Time
	lastPurge       time.Time
	consecutiveFail int
}

func NewRelay(store Store, publisher events.Publisher, log *slog.Logger) *Relay {
	return &Relay{
		store:          store,
		publisher:      publisher,
		log:            log,
		BatchSize:      50,
		PollInterval:   500 * time.Millisecond,
		PublishTimeout: 5 * time.Second,
		MaxBackoff:     30 * time.Second,
		Retention:      7 * 24 * time.Hour,
		PurgeEvery:     time.Hour,
		now:            time.Now,
	}
}

// Run publishes pending events until ctx is cancelled.
func (r *Relay) Run(ctx context.Context) {
	r.log.Info("outbox relay started", "batch", r.BatchSize, "poll", r.PollInterval.String())
	defer r.log.Info("outbox relay stopped")

	for ctx.Err() == nil {
		wait := r.PollInterval
		n, err := r.Flush(ctx)
		switch {
		case err != nil:
			if ctx.Err() != nil {
				return
			}
			r.consecutiveFail++
			wait = r.backoff()
			r.log.Error("outbox flush failed", "published", n, "err", err, "retry_in", wait.String())
		case n >= r.BatchSize:
			r.consecutiveFail = 0
			wait = 0 // more may be waiting: go again immediately
		default:
			r.consecutiveFail = 0
		}

		r.maybePurge(ctx)

		if wait > 0 && !sleep(ctx, wait) {
			return
		}
	}
}

// Flush publishes one batch and returns how many events were sent.
func (r *Relay) Flush(ctx context.Context) (int, error) {
	return r.store.Dispatch(ctx, r.BatchSize, func(ctx context.Context, m Message) error {
		ctx, cancel := context.WithTimeout(ctx, r.PublishTimeout)
		defer cancel()
		return r.publisher.Publish(ctx, m.Topic, events.Message{Body: m.Body, Type: m.Type})
	})
}

// backoff doubles the wait after each consecutive failure, up to MaxBackoff.
func (r *Relay) backoff() time.Duration {
	d := r.PollInterval
	for i := 1; i < r.consecutiveFail && d < r.MaxBackoff; i++ {
		d *= 2
	}
	return min(d, r.MaxBackoff)
}

func (r *Relay) maybePurge(ctx context.Context) {
	if r.now().Sub(r.lastPurge) < r.PurgeEvery {
		return
	}
	r.lastPurge = r.now()

	n, err := r.store.Purge(ctx, r.now().Add(-r.Retention))
	if err != nil {
		r.log.Warn("outbox purge failed", "err", err)
		return
	}
	if n > 0 {
		r.log.Info("outbox purged", "rows", n)
	}
}

func sleep(ctx context.Context, d time.Duration) bool {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-t.C:
		return true
	}
}
