package postgres

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"smart-self-checkout/internal/domain"
)

type ExitRepository struct{ pool *pgxpool.Pool }

func NewExitRepository(pool *pgxpool.Pool) *ExitRepository { return &ExitRepository{pool: pool} }

func exitDBError(err error) error {
	if err != nil && (pgconn.SafeToRetry(err) || pgconn.Timeout(err) || errors.Is(err, context.DeadlineExceeded)) {
		return domain.ErrExitUnavailable
	}
	return err
}

func (r *ExitRepository) ServerTime(ctx context.Context) (time.Time, error) {
	var now time.Time
	err := getDB(ctx, r.pool).QueryRow(ctx, "SELECT clock_timestamp()").Scan(&now)
	return now.UTC(), exitDBError(err)
}

func (r *ExitRepository) ActiveProducts(ctx context.Context) ([]domain.ExitProduct, error) {
	rows, err := getDB(ctx, r.pool).Query(ctx, `SELECT barcode, name FROM products WHERE is_active ORDER BY barcode`)
	if err != nil {
		return nil, exitDBError(err)
	}
	items, err := pgx.CollectRows(rows, pgx.RowToStructByPos[domain.ExitProduct])
	return items, exitDBError(err)
}

func (r *ExitRepository) ExitOrder(ctx context.Context, id string, lock bool) (domain.ExitOrder, error) {
	query := `
		SELECT o.id, c.store_id, o.status, o.paid_at
		FROM orders o JOIN carts c ON c.id = o.cart_id
		WHERE o.id = $1`
	if lock {
		query += " FOR UPDATE OF o"
	}
	var o domain.ExitOrder
	err := getDB(ctx, r.pool).QueryRow(ctx, query, id).Scan(&o.ID, &o.StoreID, &o.Status, &o.PaidAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return o, domain.ErrExitQR
	}
	return o, exitDBError(err)
}

// A separate statement sees a concurrent winner after waiting for the order lock.
func (r *ExitRepository) ExitState(ctx context.Context, id string) (time.Time, *time.Time, error) {
	var now time.Time
	var confirmed *time.Time
	err := getDB(ctx, r.pool).QueryRow(ctx, `
		SELECT clock_timestamp(), (
			SELECT checked_at FROM exit_scan_attempts
			WHERE order_id = $1 AND result = 'MATCH'
		)`, id).Scan(&now, &confirmed)
	if confirmed != nil {
		*confirmed = confirmed.UTC()
	}
	return now.UTC(), confirmed, exitDBError(err)
}

func (r *ExitRepository) FindAttempt(ctx context.Context, key string) (*domain.ExitAttempt, error) {
	var a domain.ExitAttempt
	err := getDB(ctx, r.pool).QueryRow(ctx, `
		SELECT id::text, order_id, checked_at, result, comparison, scanned_barcodes
		FROM exit_scan_attempts WHERE idempotency_key = $1`, key).
		Scan(&a.ID, &a.OrderID, &a.CheckedAt, &a.Result, &a.Comparison, &a.Barcodes)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	a.CheckedAt = a.CheckedAt.UTC()
	return &a, exitDBError(err)
}

func (r *ExitRepository) PaidUnitCount(ctx context.Context, orderID string) (int, error) {
	var units int
	err := getDB(ctx, r.pool).QueryRow(ctx,
		"SELECT COALESCE(SUM(quantity), 0) FROM order_items WHERE order_id = $1", orderID).Scan(&units)
	return units, exitDBError(err)
}

// Aggregate each side before joining so duplicate scans cannot multiply quantities.
func (r *ExitRepository) ItemCounts(ctx context.Context, id string, scans []string) ([]domain.ComparisonRow, error) {
	rows, err := getDB(ctx, r.pool).Query(ctx, `
		WITH paid AS (
			SELECT barcode, min(product_name) AS name, sum(quantity) AS qty
			FROM order_items WHERE order_id = $1 GROUP BY barcode
		), scanned AS (
			SELECT barcode, count(*) AS qty
			FROM unnest($2::text[]) AS s(barcode) GROUP BY barcode
		)
		SELECT barcode, coalesce(paid.name, p.name), coalesce(paid.qty, 0), coalesce(scanned.qty, 0)
		FROM paid FULL JOIN scanned USING (barcode)
		LEFT JOIN products p USING (barcode)
		ORDER BY barcode`, id, scans)
	if err != nil {
		return nil, exitDBError(err)
	}
	result, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (domain.ComparisonRow, error) {
		var item domain.ComparisonRow
		err := row.Scan(&item.Barcode, &item.ProductName, &item.Expected, &item.Scanned)
		return item, err
	})
	return result, exitDBError(err)
}

func (r *ExitRepository) InsertAttempt(ctx context.Context, key string, a *domain.ExitAttempt) error {
	// Two different orders can race for a globally unique key despite the row locks.
	err := getDB(ctx, r.pool).QueryRow(ctx, `
		INSERT INTO exit_scan_attempts (order_id, store_id, idempotency_key, scanned_barcodes, comparison, result)
		SELECT o.id, c.store_id, $2, $3, $4, $5
		FROM orders o JOIN carts c ON c.id = o.cart_id WHERE o.id = $1
		ON CONFLICT (idempotency_key) DO NOTHING
		RETURNING id::text, checked_at`, a.OrderID, key, a.Barcodes, a.Comparison, a.Result).
		Scan(&a.ID, &a.CheckedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return domain.ErrExitConflict
	}
	a.CheckedAt = a.CheckedAt.UTC()
	return exitDBError(err)
}
