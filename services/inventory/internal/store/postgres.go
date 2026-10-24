// Package store is the Postgres implementation of the inventory repository.
package store

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"micro.local/pkg/outbox"
	"micro.local/services/inventory/internal/domain"
)

type Postgres struct {
	pool *pgxpool.Pool
}

func NewPostgres(pool *pgxpool.Pool) *Postgres { return &Postgres{pool: pool} }

// markProcessed records the event id and reports false when it was already recorded.
// Within one transaction this is the idempotency guard: a concurrent duplicate blocks
// on the primary key until the first transaction finishes, then sees the conflict.
func markProcessed(ctx context.Context, tx pgx.Tx, eventID string) (bool, error) {
	tag, err := tx.Exec(ctx,
		`INSERT INTO processed_events (event_id) VALUES ($1) ON CONFLICT DO NOTHING`, eventID)
	if err != nil {
		return false, fmt.Errorf("mark event processed: %w", err)
	}
	return tag.RowsAffected() == 1, nil
}

// Reserve holds stock for every item of the order, all or nothing, and stores the event
// built by onResult in the outbox, in the same transaction as the stock change. items must
// come from domain.AggregateItems (one line per product, sorted).
//
// The result is OutcomeDuplicate when the event was already processed and OutcomeSkipped
// when the order already has a reservation record (for example it was cancelled first);
// in both cases nothing changes and onResult is not called.
func (p *Postgres) Reserve(ctx context.Context, eventID, orderID string, items []domain.Item, onResult func(domain.ReserveResult) (outbox.Message, error)) (domain.ReserveResult, error) {
	tx, err := p.pool.Begin(ctx)
	if err != nil {
		return domain.ReserveResult{}, fmt.Errorf("begin: %w", err)
	}
	defer tx.Rollback(ctx) //nolint:errcheck // no-op after a successful commit

	first, err := markProcessed(ctx, tx, eventID)
	if err != nil {
		return domain.ReserveResult{}, err
	}
	if !first {
		return domain.ReserveResult{Outcome: domain.OutcomeDuplicate}, nil
	}

	var existing string
	err = tx.QueryRow(ctx, `SELECT status FROM reservations WHERE order_id = $1 FOR UPDATE`, orderID).Scan(&existing)
	switch {
	case err == nil:
		// Another event already settled this order (typically a cancel that overtook the reservation).
		if err := tx.Commit(ctx); err != nil {
			return domain.ReserveResult{}, fmt.Errorf("commit: %w", err)
		}
		return domain.ReserveResult{Outcome: domain.OutcomeSkipped}, nil
	case !errors.Is(err, pgx.ErrNoRows):
		return domain.ReserveResult{}, fmt.Errorf("read reservation: %w", err)
	}

	result, err := p.tryHold(ctx, tx, items)
	if err != nil {
		return domain.ReserveResult{}, err
	}

	status := domain.ReservationReserved
	if result.Outcome == domain.OutcomeRejected {
		status = domain.ReservationRejected
	}
	if _, err := tx.Exec(ctx,
		`INSERT INTO reservations (order_id, status, reason) VALUES ($1, $2, $3)`,
		orderID, string(status), result.Reason); err != nil {
		return domain.ReserveResult{}, fmt.Errorf("insert reservation: %w", err)
	}
	if result.Outcome == domain.OutcomeReserved {
		for _, it := range items {
			if _, err := tx.Exec(ctx,
				`INSERT INTO reservation_items (order_id, product_id, quantity) VALUES ($1, $2, $3)`,
				orderID, it.ProductID, it.Quantity); err != nil {
				return domain.ReserveResult{}, fmt.Errorf("insert reservation item: %w", err)
			}
		}
	}

	msg, err := onResult(result)
	if err != nil {
		return domain.ReserveResult{}, err
	}
	if err := outbox.Insert(ctx, tx, msg); err != nil {
		return domain.ReserveResult{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return domain.ReserveResult{}, fmt.Errorf("commit: %w", err)
	}
	return result, nil
}

// tryHold decrements the stock of every item inside a savepoint. If any product is short
// the savepoint is rolled back, so no partial reservation survives, and the result says which.
func (p *Postgres) tryHold(ctx context.Context, tx pgx.Tx, items []domain.Item) (domain.ReserveResult, error) {
	sp, err := tx.Begin(ctx) // a savepoint
	if err != nil {
		return domain.ReserveResult{}, fmt.Errorf("savepoint: %w", err)
	}

	for _, it := range items {
		tag, err := sp.Exec(ctx,
			`UPDATE stock SET available = available - $2, updated_at = now()
			 WHERE product_id = $1 AND available >= $2`, it.ProductID, it.Quantity)
		if err != nil {
			_ = sp.Rollback(ctx)
			return domain.ReserveResult{}, fmt.Errorf("hold stock of %s: %w", it.ProductID, err)
		}
		if tag.RowsAffected() == 0 {
			if err := sp.Rollback(ctx); err != nil {
				return domain.ReserveResult{}, fmt.Errorf("rollback savepoint: %w", err)
			}
			return domain.ReserveResult{
				Outcome:   domain.OutcomeRejected,
				ProductID: it.ProductID,
				Reason:    fmt.Sprintf("insufficient stock for %s", it.ProductID),
			}, nil
		}
	}

	if err := sp.Commit(ctx); err != nil {
		return domain.ReserveResult{}, fmt.Errorf("release savepoint: %w", err)
	}
	return domain.ReserveResult{Outcome: domain.OutcomeReserved}, nil
}

// Release undoes the reservation of a cancelled order. If the cancel arrives before the
// reservation, it records that fact so the reservation is skipped when it shows up.
func (p *Postgres) Release(ctx context.Context, eventID, orderID string) (domain.Outcome, error) {
	tx, err := p.pool.Begin(ctx)
	if err != nil {
		return "", fmt.Errorf("begin: %w", err)
	}
	defer tx.Rollback(ctx) //nolint:errcheck // no-op after a successful commit

	first, err := markProcessed(ctx, tx, eventID)
	if err != nil {
		return "", err
	}
	if !first {
		return domain.OutcomeDuplicate, nil
	}

	var status string
	err = tx.QueryRow(ctx, `SELECT status FROM reservations WHERE order_id = $1 FOR UPDATE`, orderID).Scan(&status)

	var outcome domain.Outcome
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		if _, err := tx.Exec(ctx,
			`INSERT INTO reservations (order_id, status, reason) VALUES ($1, 'CANCELLED', 'cancelled before reservation')`,
			orderID); err != nil {
			return "", fmt.Errorf("record early cancel: %w", err)
		}
		outcome = domain.OutcomeCancelledEarly

	case err != nil:
		return "", fmt.Errorf("read reservation: %w", err)

	case domain.ReservationStatus(status) == domain.ReservationReserved:
		if _, err := tx.Exec(ctx,
			`UPDATE stock s SET available = s.available + ri.quantity, updated_at = now()
			 FROM reservation_items ri
			 WHERE ri.order_id = $1 AND s.product_id = ri.product_id`, orderID); err != nil {
			return "", fmt.Errorf("return stock: %w", err)
		}
		if _, err := tx.Exec(ctx,
			`UPDATE reservations SET status = 'RELEASED', updated_at = now() WHERE order_id = $1`, orderID); err != nil {
			return "", fmt.Errorf("mark released: %w", err)
		}
		outcome = domain.OutcomeReleased

	case domain.ReservationStatus(status) == domain.ReservationRejected:
		// Nothing was held; just remember that the order is cancelled.
		if _, err := tx.Exec(ctx,
			`UPDATE reservations SET status = 'CANCELLED', updated_at = now() WHERE order_id = $1`, orderID); err != nil {
			return "", fmt.Errorf("mark cancelled: %w", err)
		}
		outcome = domain.OutcomeNoop

	default: // RELEASED or CANCELLED already
		outcome = domain.OutcomeNoop
	}

	if err := tx.Commit(ctx); err != nil {
		return "", fmt.Errorf("commit: %w", err)
	}
	return outcome, nil
}

// SetStock sets the available quantity of a product, creating it if needed.
// Stock already held by reservations is not part of "available" and is unaffected.
func (p *Postgres) SetStock(ctx context.Context, productID string, available int) (domain.Stock, error) {
	var s domain.Stock
	err := p.pool.QueryRow(ctx,
		`INSERT INTO stock (product_id, available) VALUES ($1, $2)
		 ON CONFLICT (product_id) DO UPDATE SET available = EXCLUDED.available, updated_at = now()
		 RETURNING product_id, available`, productID, available).Scan(&s.ProductID, &s.Available)
	if err != nil {
		return domain.Stock{}, fmt.Errorf("set stock: %w", err)
	}
	return s, nil
}

func (p *Postgres) GetStock(ctx context.Context, productID string) (domain.Stock, error) {
	var s domain.Stock
	err := p.pool.QueryRow(ctx,
		`SELECT product_id, available FROM stock WHERE product_id = $1`, productID).Scan(&s.ProductID, &s.Available)
	if errors.Is(err, pgx.ErrNoRows) {
		return domain.Stock{}, domain.ErrNotFound
	}
	if err != nil {
		return domain.Stock{}, fmt.Errorf("get stock: %w", err)
	}
	return s, nil
}

func (p *Postgres) GetReservation(ctx context.Context, orderID string) (domain.Reservation, error) {
	var r domain.Reservation
	var status string
	err := p.pool.QueryRow(ctx,
		`SELECT order_id, status, reason FROM reservations WHERE order_id = $1`, orderID).Scan(&r.OrderID, &status, &r.Reason)
	if errors.Is(err, pgx.ErrNoRows) {
		return domain.Reservation{}, domain.ErrNotFound
	}
	if err != nil {
		return domain.Reservation{}, fmt.Errorf("get reservation: %w", err)
	}
	r.Status = domain.ReservationStatus(status)

	rows, err := p.pool.Query(ctx,
		`SELECT product_id, quantity FROM reservation_items WHERE order_id = $1 ORDER BY product_id`, orderID)
	if err != nil {
		return domain.Reservation{}, fmt.Errorf("get reservation items: %w", err)
	}
	r.Items, err = pgx.CollectRows(rows, func(row pgx.CollectableRow) (domain.Item, error) {
		var it domain.Item
		err := row.Scan(&it.ProductID, &it.Quantity)
		return it, err
	})
	if err != nil {
		return domain.Reservation{}, fmt.Errorf("read reservation items: %w", err)
	}
	if r.Items == nil {
		r.Items = []domain.Item{}
	}
	return r, nil
}
