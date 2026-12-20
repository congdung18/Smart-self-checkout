package postgres

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"smart-self-checkout/internal/domain"
)

const defaultCartRandomBytes = 4

type CartRepository struct {
	pool *pgxpool.Pool
}

func NewCartRepository(pool *pgxpool.Pool) *CartRepository {
	return &CartRepository{pool: pool}
}

func generateID(prefix string) string {
	b := make([]byte, defaultCartRandomBytes)
	_, _ = rand.Read(b)
	return fmt.Sprintf("%s-%s", prefix, hex.EncodeToString(b))
}

func (r *CartRepository) CreateCart(ctx context.Context, storeID string) (*domain.Cart, error) {
	db := getDB(ctx, r.pool)
	cartID := generateID(domain.DefaultCartIDPrefix)
	query := `
		INSERT INTO carts (id, store_id, status)
		VALUES ($1, $2, $3)
		RETURNING id, store_id, status, created_at
	`
	var c domain.Cart
	err := db.QueryRow(ctx, query, cartID, storeID, string(domain.CartStatusActive)).Scan(&c.ID, &c.StoreID, &c.Status, &c.CreatedAt)
	if err != nil {
		return nil, err
	}
	return &c, nil
}

func (r *CartRepository) GetCart(ctx context.Context, cartID string) (*domain.Cart, error) {
	return r.getCart(ctx, cartID, false)
}

func (r *CartRepository) getCart(ctx context.Context, cartID string, forUpdate bool) (*domain.Cart, error) {
	db := getDB(ctx, r.pool)
	query := `SELECT id, store_id, status, created_at FROM carts WHERE id = $1`
	if forUpdate {
		query += ` FOR UPDATE`
	}
	var c domain.Cart
	err := db.QueryRow(ctx, query, cartID).Scan(&c.ID, &c.StoreID, &c.Status, &c.CreatedAt)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, domain.ErrCartNotFound
		}
		return nil, err
	}
	return &c, nil
}

func (r *CartRepository) GetCartSummary(ctx context.Context, cartID string) (*domain.CartSummary, error) {
	return r.getCartSummary(ctx, cartID, false)
}

// GetCartSummaryForUpdate khóa dòng cart bằng FOR UPDATE trong transaction để chống race condition khi checkout
func (r *CartRepository) GetCartSummaryForUpdate(ctx context.Context, cartID string) (*domain.CartSummary, error) {
	return r.getCartSummary(ctx, cartID, true)
}

func (r *CartRepository) getCartSummary(ctx context.Context, cartID string, forUpdate bool) (*domain.CartSummary, error) {
	cart, err := r.getCart(ctx, cartID, forUpdate)
	if err != nil {
		return nil, err
	}

	db := getDB(ctx, r.pool)
	query := `
		SELECT ci.cart_id, ci.barcode, p.name, p.price, ci.quantity, (p.price::bigint * ci.quantity) AS subtotal, COALESCE(p.image_url, ''), p.is_active
		FROM cart_items ci
		JOIN products p ON ci.barcode = p.barcode
		WHERE ci.cart_id = $1
		ORDER BY ci.barcode ASC
	`
	rows, err := db.Query(ctx, query, cartID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var items []domain.CartItem
	var total int
	for rows.Next() {
		var it domain.CartItem
		if err := rows.Scan(&it.CartID, &it.Barcode, &it.Name, &it.UnitPrice, &it.Quantity, &it.Subtotal, &it.ImageURL, &it.IsActive); err != nil {
			return nil, err
		}
		total += it.Subtotal
		items = append(items, it)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}

	if items == nil {
		items = []domain.CartItem{}
	}

	return &domain.CartSummary{
		CartID:      cart.ID,
		StoreID:     cart.StoreID,
		Status:      cart.Status,
		Items:       items,
		TotalAmount: total,
	}, nil
}

func (r *CartRepository) AddItem(ctx context.Context, cartID string, barcode string, quantity int) error {
	db := getDB(ctx, r.pool)
	query := `
		INSERT INTO cart_items (cart_id, barcode, quantity)
		VALUES ($1, $2, $3)
		ON CONFLICT (cart_id, barcode)
		DO UPDATE SET quantity = cart_items.quantity + EXCLUDED.quantity
	`
	_, err := db.Exec(ctx, query, cartID, barcode, quantity)
	return err
}

func (r *CartRepository) UpdateItemQuantity(ctx context.Context, cartID string, barcode string, quantity int) error {
	db := getDB(ctx, r.pool)
	if quantity <= 0 {
		return r.RemoveItem(ctx, cartID, barcode)
	}
	query := `
		UPDATE cart_items
		SET quantity = $3
		WHERE cart_id = $1 AND barcode = $2
	`
	cmdTag, err := db.Exec(ctx, query, cartID, barcode, quantity)
	if err != nil {
		return err
	}
	if cmdTag.RowsAffected() == 0 {
		return domain.ErrNotFound
	}
	return nil
}

func (r *CartRepository) RemoveItem(ctx context.Context, cartID string, barcode string) error {
	db := getDB(ctx, r.pool)
	query := `DELETE FROM cart_items WHERE cart_id = $1 AND barcode = $2`
	_, err := db.Exec(ctx, query, cartID, barcode)
	return err
}

func (r *CartRepository) UpdateCartStatus(ctx context.Context, cartID string, status domain.CartStatus) error {
	db := getDB(ctx, r.pool)
	query := `UPDATE carts SET status = $2 WHERE id = $1`
	_, err := db.Exec(ctx, query, cartID, string(status))
	return err
}

// MarkCartCheckedOut chuyển giỏ hàng từ ACTIVE sang CHECKED_OUT có điều kiện nguyên tử
func (r *CartRepository) MarkCartCheckedOut(ctx context.Context, cartID string) error {
	return r.transitionFromActive(ctx, cartID, domain.CartStatusCheckedOut, domain.ErrCartCheckedOut)
}

// MarkCartAbandoned chuyển giỏ hàng từ ACTIVE sang ABANDONED có điều kiện nguyên tử
func (r *CartRepository) MarkCartAbandoned(ctx context.Context, cartID string) error {
	return r.transitionFromActive(ctx, cartID, domain.CartStatusAbandoned, domain.ErrCartAbandoned)
}

func (r *CartRepository) transitionFromActive(ctx context.Context, cartID string, nextStatus domain.CartStatus, fallbackErr error) error {
	db := getDB(ctx, r.pool)
	query := `UPDATE carts SET status = $2 WHERE id = $1 AND status = $3`
	cmdTag, err := db.Exec(ctx, query, cartID, string(nextStatus), string(domain.CartStatusActive))
	if err != nil {
		return err
	}
	if cmdTag.RowsAffected() == 0 {
		cart, getErr := r.GetCart(ctx, cartID)
		if getErr != nil {
			return getErr
		}
		if cart.Status == domain.CartStatusCheckedOut {
			return domain.ErrCartCheckedOut
		}
		if cart.Status == domain.CartStatusAbandoned {
			return domain.ErrCartAbandoned
		}
		return fallbackErr
	}
	return nil
}
