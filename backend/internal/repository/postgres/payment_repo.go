package postgres

import (
	"context"

	"github.com/jackc/pgx/v5/pgxpool"
	"smart-self-checkout/internal/domain"
)

type PaymentRepository struct {
	pool *pgxpool.Pool
}

func NewPaymentRepository(pool *pgxpool.Pool) *PaymentRepository {
	return &PaymentRepository{pool: pool}
}

func (r *PaymentRepository) ExistsByTransactionID(ctx context.Context, transactionID string) (bool, error) {
	db := getDB(ctx, r.pool)
	query := `SELECT EXISTS(SELECT 1 FROM payment_transactions WHERE id = $1)`
	var exists bool
	err := db.QueryRow(ctx, query, transactionID).Scan(&exists)
	return exists, err
}

func (r *PaymentRepository) CreateTransaction(ctx context.Context, tx *domain.PaymentTransaction) error {
	db := getDB(ctx, r.pool)
	query := `
		INSERT INTO payment_transactions (id, order_id, provider, amount, reference_memo, status, created_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7)
	`
	_, err := db.Exec(ctx, query, tx.ID, tx.OrderID, tx.Provider, tx.Amount, tx.ReferenceMemo, tx.Status, tx.CreatedAt)
	return err
}
