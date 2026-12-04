package postgres

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"smart-self-checkout/internal/domain"
)

type PaymentRepository struct {
	pool *pgxpool.Pool
}

func NewPaymentRepository(pool *pgxpool.Pool) *PaymentRepository {
	return &PaymentRepository{pool: pool}
}

func (r *PaymentRepository) GetByTransactionID(ctx context.Context, transactionID string) (*domain.PaymentTransaction, error) {
	db := getDB(ctx, r.pool)
	query := `
		SELECT id, order_id, provider, amount, reference_memo, status, created_at
		FROM payment_transactions
		WHERE id = $1
	`
	var tx domain.PaymentTransaction
	err := db.QueryRow(ctx, query, transactionID).Scan(
		&tx.ID, &tx.OrderID, &tx.Provider, &tx.Amount, &tx.ReferenceMemo, &tx.Status, &tx.CreatedAt,
	)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, domain.ErrNotFound
		}
		return nil, err
	}
	return &tx, nil
}

func (r *PaymentRepository) CreateTransaction(ctx context.Context, tx *domain.PaymentTransaction) error {
	db := getDB(ctx, r.pool)
	query := `
		INSERT INTO payment_transactions (id, order_id, provider, amount, reference_memo, status, created_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7)
	`
	_, err := db.Exec(ctx, query, tx.ID, tx.OrderID, tx.Provider, tx.Amount, tx.ReferenceMemo, tx.Status, tx.CreatedAt)
	if err != nil {
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == "23505" {
			return domain.ErrDuplicateCallback
		}
		return err
	}
	return nil
}
