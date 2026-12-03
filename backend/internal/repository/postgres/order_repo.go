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

type OrderRepository struct {
	pool *pgxpool.Pool
}

func NewOrderRepository(pool *pgxpool.Pool) *OrderRepository {
	return &OrderRepository{pool: pool}
}

func (r *OrderRepository) CreateOrder(ctx context.Context, order *domain.Order, items []domain.OrderItem) error {
	db := getDB(ctx, r.pool)
	var idempKey *string
	if order.IdempotencyKey != "" {
		idempKey = &order.IdempotencyKey
	}
	orderQuery := `
		INSERT INTO orders (id, cart_id, idempotency_key, total_amount, status, created_at, expires_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7)
	`
	_, err := db.Exec(ctx, orderQuery, order.ID, order.CartID, idempKey, order.TotalAmount, string(order.Status), order.CreatedAt, order.ExpiresAt)
	if err != nil {
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == "23505" {
			switch pgErr.ConstraintName {
			case "uq_orders_idempotency_key":
				return domain.ErrIdempotencyKeyConflict
			case "uq_orders_active_cart":
				return domain.ErrCartCheckedOut
			}
		}
		return err
	}

	itemQuery := `
		INSERT INTO order_items (order_id, barcode, product_name, unit_price, quantity, subtotal)
		VALUES ($1, $2, $3, $4, $5, $6)
	`
	for _, it := range items {
		_, err := db.Exec(ctx, itemQuery, it.OrderID, it.Barcode, it.ProductName, it.UnitPrice, it.Quantity, it.Subtotal)
		if err != nil {
			return err
		}
	}

	return nil
}

func scanOrderRow(row pgx.Row) (*domain.Order, error) {
	var o domain.Order
	var statusStr string
	err := row.Scan(
		&o.ID, &o.CartID, &o.IdempotencyKey, &o.TotalAmount, &statusStr, &o.CreatedAt, &o.PaidAt, &o.ExpiresAt,
	)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, domain.ErrOrderNotFound
		}
		return nil, err
	}
	o.Status = domain.OrderStatus(statusStr)
	return &o, nil
}

func (r *OrderRepository) GetByID(ctx context.Context, orderID string) (*domain.Order, error) {
	db := getDB(ctx, r.pool)
	query := `
		SELECT id, cart_id, COALESCE(idempotency_key, ''), total_amount, status, created_at, paid_at, expires_at
		FROM orders
		WHERE id = $1
	`
	return scanOrderRow(db.QueryRow(ctx, query, orderID))
}

func (r *OrderRepository) GetByIdempotencyKey(ctx context.Context, key string) (*domain.Order, error) {
	db := getDB(ctx, r.pool)
	query := `
		SELECT id, cart_id, COALESCE(idempotency_key, ''), total_amount, status, created_at, paid_at, expires_at
		FROM orders
		WHERE idempotency_key = $1
	`
	return scanOrderRow(db.QueryRow(ctx, query, key))
}

func (r *OrderRepository) GetWithItems(ctx context.Context, orderID string) (*domain.Order, []domain.OrderItem, error) {
	order, err := r.GetByID(ctx, orderID)
	if err != nil {
		return nil, nil, err
	}

	db := getDB(ctx, r.pool)
	itemQuery := `
		SELECT id, order_id, barcode, product_name, unit_price, quantity, subtotal
		FROM order_items
		WHERE order_id = $1
		ORDER BY id ASC
	`
	rows, err := db.Query(ctx, itemQuery, orderID)
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()

	var items []domain.OrderItem
	for rows.Next() {
		var it domain.OrderItem
		if err := rows.Scan(&it.ID, &it.OrderID, &it.Barcode, &it.ProductName, &it.UnitPrice, &it.Quantity, &it.Subtotal); err != nil {
			return nil, nil, err
		}
		items = append(items, it)
	}
	if err := rows.Err(); err != nil {
		return nil, nil, err
	}

	return order, items, nil
}

// GetWithItemsForUpdate khóa dòng order bằng FOR UPDATE để chống Race Condition khi có nhiều luồng thanh toán đồng thời
func (r *OrderRepository) GetWithItemsForUpdate(ctx context.Context, orderID string) (*domain.Order, []domain.OrderItem, error) {
	db := getDB(ctx, r.pool)
	query := `
		SELECT id, cart_id, total_amount, status, created_at, paid_at, expires_at
		FROM orders
		WHERE id = $1
		FOR UPDATE
	`
	var o domain.Order
	var statusStr string
	err := db.QueryRow(ctx, query, orderID).Scan(
		&o.ID, &o.CartID, &o.TotalAmount, &statusStr, &o.CreatedAt, &o.PaidAt, &o.ExpiresAt,
	)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, nil, domain.ErrOrderNotFound
		}
		return nil, nil, err
	}
	o.Status = domain.OrderStatus(statusStr)

	itemQuery := `
		SELECT id, order_id, barcode, product_name, unit_price, quantity, subtotal
		FROM order_items
		WHERE order_id = $1
		ORDER BY id ASC
	`
	rows, err := db.Query(ctx, itemQuery, orderID)
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()

	var items []domain.OrderItem
	for rows.Next() {
		var it domain.OrderItem
		if err := rows.Scan(&it.ID, &it.OrderID, &it.Barcode, &it.ProductName, &it.UnitPrice, &it.Quantity, &it.Subtotal); err != nil {
			return nil, nil, err
		}
		items = append(items, it)
	}
	if err := rows.Err(); err != nil {
		return nil, nil, err
	}

	return &o, items, nil
}

func (r *OrderRepository) UpdateStatus(ctx context.Context, orderID string, status domain.OrderStatus, paidAt *time.Time) error {
	db := getDB(ctx, r.pool)
	query := `
		UPDATE orders
		SET status = $2, paid_at = $3
		WHERE id = $1
	`
	cmdTag, err := db.Exec(ctx, query, orderID, string(status), paidAt)
	if err != nil {
		return err
	}
	if cmdTag.RowsAffected() == 0 {
		return domain.ErrOrderNotFound
	}
	return nil
}

func (r *OrderRepository) GetExpiredPendingOrders(ctx context.Context, now time.Time, limit int) ([]*domain.Order, error) {
	db := getDB(ctx, r.pool)
	query := `
		SELECT id, cart_id, total_amount, status, created_at, paid_at, expires_at
		FROM orders
		WHERE status = 'PENDING' AND expires_at < $1
		ORDER BY expires_at ASC
		LIMIT $2
	`
	rows, err := db.Query(ctx, query, now, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var orders []*domain.Order
	for rows.Next() {
		var o domain.Order
		var statusStr string
		if err := rows.Scan(&o.ID, &o.CartID, &o.TotalAmount, &statusStr, &o.CreatedAt, &o.PaidAt, &o.ExpiresAt); err != nil {
			return nil, err
		}
		o.Status = domain.OrderStatus(statusStr)
		orders = append(orders, &o)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}

	return orders, nil
}
