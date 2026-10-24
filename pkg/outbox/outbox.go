// Package outbox implements the transactional outbox shared by the services:
// events are inserted in the same transaction as the business change, and a relay
// publishes them afterwards, so no event is lost or invented.
package outbox

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Schema creates the outbox table. Services copy it into their own migrations
// (a service owns its schema); tests use it directly.
const Schema = `
CREATE TABLE IF NOT EXISTS outbox (
    id           UUID        PRIMARY KEY,
    topic        TEXT        NOT NULL,
    event_type   TEXT        NOT NULL,
    body         TEXT        NOT NULL,
    created_at   TIMESTAMPTZ NOT NULL DEFAULT now(),
    published_at TIMESTAMPTZ
);
CREATE INDEX IF NOT EXISTS outbox_unpublished_idx ON outbox (created_at, id) WHERE published_at IS NULL;
CREATE INDEX IF NOT EXISTS outbox_published_idx ON outbox (published_at) WHERE published_at IS NOT NULL;
`

// Message is an event waiting to be published.
type Message struct {
	ID    string // event id; unique
	Topic string
	Type  string
	Body  []byte // encoded event envelope
}

// Execer is satisfied by pgx.Tx and *pgxpool.Pool.
type Execer interface {
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
}

// Insert stores msg. Call it with the transaction that performs the business change.
func Insert(ctx context.Context, tx Execer, msg Message) error {
	if _, err := tx.Exec(ctx,
		`INSERT INTO outbox (id, topic, event_type, body) VALUES ($1, $2, $3, $4)`,
		msg.ID, msg.Topic, msg.Type, string(msg.Body),
	); err != nil {
		return fmt.Errorf("insert outbox: %w", err)
	}
	return nil
}

// Store reads and updates the outbox of one database.
type Store interface {
	Dispatch(ctx context.Context, limit int, publish func(context.Context, Message) error) (int, error)
	Purge(ctx context.Context, cutoff time.Time) (int64, error)
}

// PGStore is the Postgres implementation of Store.
type PGStore struct{ pool *pgxpool.Pool }

func NewPGStore(pool *pgxpool.Pool) *PGStore { return &PGStore{pool: pool} }

// Dispatch publishes up to limit unpublished events, oldest first, and marks the
// successful ones as published. It returns how many were published.
//
// Rows are locked with FOR UPDATE SKIP LOCKED, so several relay instances can run at
// once without sending the same event at the same moment. Delivery is still
// at-least-once: if the process dies after publish but before the commit, the event
// is sent again, which is why consumers deduplicate on the event id.
//
// On the first publish error it stops, keeps the events published so far, and returns the error.
func (s *PGStore) Dispatch(ctx context.Context, limit int, publish func(context.Context, Message) error) (int, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return 0, fmt.Errorf("begin: %w", err)
	}
	defer tx.Rollback(ctx) //nolint:errcheck // no-op after a successful commit

	rows, err := tx.Query(ctx,
		`SELECT id, topic, event_type, body FROM outbox
		 WHERE published_at IS NULL
		 ORDER BY created_at, id
		 LIMIT $1
		 FOR UPDATE SKIP LOCKED`, limit)
	if err != nil {
		return 0, fmt.Errorf("select outbox: %w", err)
	}
	batch, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (Message, error) {
		var m Message
		var body string
		err := r.Scan(&m.ID, &m.Topic, &m.Type, &body)
		m.Body = []byte(body)
		return m, err
	})
	if err != nil {
		return 0, fmt.Errorf("read outbox: %w", err)
	}

	var published []string
	var publishErr error
	for _, m := range batch {
		if publishErr = publish(ctx, m); publishErr != nil {
			publishErr = fmt.Errorf("publish %s (%s): %w", m.ID, m.Type, publishErr)
			break
		}
		published = append(published, m.ID)
	}

	if len(published) > 0 {
		if _, err := tx.Exec(ctx,
			`UPDATE outbox SET published_at = now() WHERE id = ANY($1::uuid[])`, published,
		); err != nil {
			return 0, fmt.Errorf("mark published: %w", err)
		}
		if err := tx.Commit(ctx); err != nil {
			return 0, fmt.Errorf("commit: %w", err)
		}
	}
	return len(published), publishErr
}

// Purge deletes events published before cutoff and returns how many were removed.
func (s *PGStore) Purge(ctx context.Context, cutoff time.Time) (int64, error) {
	tag, err := s.pool.Exec(ctx, `DELETE FROM outbox WHERE published_at IS NOT NULL AND published_at < $1`, cutoff)
	if err != nil {
		return 0, fmt.Errorf("purge outbox: %w", err)
	}
	return tag.RowsAffected(), nil
}
