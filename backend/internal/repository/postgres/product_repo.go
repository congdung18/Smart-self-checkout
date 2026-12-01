package postgres

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"smart-self-checkout/internal/domain"
)

type ProductRepository struct {
	pool *pgxpool.Pool
}

func NewProductRepository(pool *pgxpool.Pool) *ProductRepository {
	return &ProductRepository{pool: pool}
}

func (r *ProductRepository) GetByBarcode(ctx context.Context, barcode string) (*domain.Product, error) {
	db := getDB(ctx, r.pool)
	query := `
		SELECT barcode, name, price, stock, COALESCE(image_url, ''), is_active
		FROM products
		WHERE barcode = $1
	`
	var p domain.Product
	err := db.QueryRow(ctx, query, barcode).Scan(
		&p.Barcode, &p.Name, &p.Price, &p.Stock, &p.ImageURL, &p.IsActive,
	)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, domain.ErrProductNotFound
		}
		return nil, err
	}
	return &p, nil
}

// DecrementStock trừ tồn kho nguyên tử. Lưu ý spec Phase 1 cho phép stock < 0 khi bán thực tế tại quầy
func (r *ProductRepository) DecrementStock(ctx context.Context, barcode string, quantity int) error {
	db := getDB(ctx, r.pool)
	query := `
		UPDATE products
		SET stock = stock - $1
		WHERE barcode = $2
	`
	cmdTag, err := db.Exec(ctx, query, quantity, barcode)
	if err != nil {
		return err
	}
	if cmdTag.RowsAffected() == 0 {
		return domain.ErrProductNotFound
	}
	return nil
}
