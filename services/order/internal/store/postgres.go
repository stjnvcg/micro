// Package store is the Postgres implementation of the order repository.
package store

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"micro.local/pkg/outbox"
	"micro.local/services/order/internal/domain"
)

type Postgres struct {
	pool *pgxpool.Pool
}

func NewPostgres(pool *pgxpool.Pool) *Postgres { return &Postgres{pool: pool} }

const orderColumns = "id, user_id, status, total_cents, created_at, updated_at"

func (p *Postgres) Create(ctx context.Context, o domain.Order, msg outbox.Message) error {
	tx, err := p.pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("begin: %w", err)
	}
	defer tx.Rollback(ctx) //nolint:errcheck // no-op after a successful commit

	if _, err := tx.Exec(ctx,
		`INSERT INTO orders (`+orderColumns+`) VALUES ($1, $2, $3, $4, $5, $6)`,
		o.ID, o.UserID, string(o.Status), o.TotalCents, o.CreatedAt, o.UpdatedAt,
	); err != nil {
		return fmt.Errorf("insert order: %w", err)
	}

	batch := &pgx.Batch{}
	for i, it := range o.Items {
		batch.Queue(
			`INSERT INTO order_items (order_id, position, product_id, quantity, unit_price_cents)
			 VALUES ($1, $2, $3, $4, $5)`,
			o.ID, i, it.ProductID, it.Quantity, it.UnitPriceCents,
		)
	}
	res := tx.SendBatch(ctx, batch)
	for range o.Items {
		if _, err := res.Exec(); err != nil {
			_ = res.Close()
			return fmt.Errorf("insert item: %w", err)
		}
	}
	if err := res.Close(); err != nil {
		return fmt.Errorf("insert items: %w", err)
	}

	if err := outbox.Insert(ctx, tx, msg); err != nil {
		return err
	}

	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("commit: %w", err)
	}
	return nil
}

func (p *Postgres) Get(ctx context.Context, id, userID string) (domain.Order, error) {
	row := p.pool.QueryRow(ctx,
		`SELECT `+orderColumns+` FROM orders WHERE id = $1 AND user_id = $2`, id, userID)
	o, err := scanOrder(row)
	if err != nil {
		return domain.Order{}, err
	}

	items, err := p.loadItems(ctx, []string{o.ID})
	if err != nil {
		return domain.Order{}, err
	}
	o.Items = items[o.ID]
	return o, nil
}

func (p *Postgres) List(ctx context.Context, userID string, limit, offset int) ([]domain.Order, error) {
	rows, err := p.pool.Query(ctx,
		`SELECT `+orderColumns+` FROM orders
		 WHERE user_id = $1
		 ORDER BY created_at DESC, id DESC
		 LIMIT $2 OFFSET $3`, userID, limit, offset)
	if err != nil {
		return nil, fmt.Errorf("list orders: %w", err)
	}
	defer rows.Close()

	var orders []domain.Order
	var ids []string
	for rows.Next() {
		o, err := scanOrder(rows)
		if err != nil {
			return nil, err
		}
		orders = append(orders, o)
		ids = append(ids, o.ID)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list orders: %w", err)
	}
	if len(orders) == 0 {
		return nil, nil
	}

	items, err := p.loadItems(ctx, ids)
	if err != nil {
		return nil, err
	}
	for i := range orders {
		orders[i].Items = items[orders[i].ID]
	}
	return orders, nil
}

func (p *Postgres) UpdateStatus(ctx context.Context, id, userID string, from, to domain.Status, at time.Time, msg outbox.Message) (domain.Order, error) {
	return p.updateStatus(ctx, id, &userID, from, to, at, func(domain.Order) (outbox.Message, error) { return msg, nil })
}

// Transition changes the status of any user's order. It is for saga events, which
// are not issued on behalf of a user. event builds the outbox message from the updated order.
func (p *Postgres) Transition(ctx context.Context, id string, from, to domain.Status, at time.Time, event func(domain.Order) (outbox.Message, error)) (domain.Order, error) {
	return p.updateStatus(ctx, id, nil, from, to, at, event)
}

// updateStatus is a compare-and-set on the status. userID == nil means "any owner".
func (p *Postgres) updateStatus(ctx context.Context, id string, userID *string, from, to domain.Status, at time.Time, event func(domain.Order) (outbox.Message, error)) (domain.Order, error) {
	tx, err := p.pool.Begin(ctx)
	if err != nil {
		return domain.Order{}, fmt.Errorf("begin: %w", err)
	}
	defer tx.Rollback(ctx) //nolint:errcheck // no-op after a successful commit

	row := tx.QueryRow(ctx,
		`UPDATE orders SET status = $4, updated_at = $5
		 WHERE id = $1 AND ($2::text IS NULL OR user_id = $2) AND status = $3
		 RETURNING `+orderColumns, id, userID, string(from), string(to), at)

	o, err := scanOrder(row)
	switch {
	case errors.Is(err, domain.ErrNotFound):
		// Either there is no such order for this owner, or its status is no longer `from`.
		var exists bool
		if qerr := p.pool.QueryRow(ctx,
			`SELECT EXISTS (SELECT 1 FROM orders WHERE id = $1 AND ($2::text IS NULL OR user_id = $2))`, id, userID,
		).Scan(&exists); qerr != nil {
			return domain.Order{}, fmt.Errorf("check order: %w", qerr)
		}
		if exists {
			return domain.Order{}, domain.ErrInvalidStatus
		}
		return domain.Order{}, domain.ErrNotFound
	case err != nil:
		return domain.Order{}, err
	}

	// The event is stored only when the status really changed, in the same transaction.
	msg, err := event(o)
	if err != nil {
		return domain.Order{}, err
	}
	if err := outbox.Insert(ctx, tx, msg); err != nil {
		return domain.Order{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return domain.Order{}, fmt.Errorf("commit: %w", err)
	}

	items, err := p.loadItems(ctx, []string{o.ID})
	if err != nil {
		return domain.Order{}, err
	}
	o.Items = items[o.ID]
	return o, nil
}

func (p *Postgres) loadItems(ctx context.Context, orderIDs []string) (map[string][]domain.Item, error) {
	rows, err := p.pool.Query(ctx,
		`SELECT order_id, product_id, quantity, unit_price_cents
		 FROM order_items WHERE order_id = ANY($1::uuid[])
		 ORDER BY order_id, position`, orderIDs)
	if err != nil {
		return nil, fmt.Errorf("load items: %w", err)
	}
	defer rows.Close()

	out := make(map[string][]domain.Item, len(orderIDs))
	for rows.Next() {
		var orderID string
		var it domain.Item
		if err := rows.Scan(&orderID, &it.ProductID, &it.Quantity, &it.UnitPriceCents); err != nil {
			return nil, fmt.Errorf("scan item: %w", err)
		}
		out[orderID] = append(out[orderID], it)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("load items: %w", err)
	}
	return out, nil
}

func scanOrder(row pgx.Row) (domain.Order, error) {
	var o domain.Order
	var status string
	err := row.Scan(&o.ID, &o.UserID, &status, &o.TotalCents, &o.CreatedAt, &o.UpdatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return domain.Order{}, domain.ErrNotFound
	}
	if err != nil {
		return domain.Order{}, fmt.Errorf("scan order: %w", err)
	}
	o.Status = domain.Status(status)
	return o, nil
}
