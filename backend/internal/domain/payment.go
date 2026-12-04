package domain

import (
	"context"
	"time"
)

const (
	ProviderVietQR             = "VIETQR"
	ProviderSimulated          = "SIMULATED"
	PaymentStatusSuccess       = "SUCCESS"
	PaymentStatusFailed        = "FAILED"
	DefaultMaxTransactionIDLen = 64
)

type PaymentTransaction struct {
	ID            string    `json:"id"`
	OrderID       string    `json:"order_id"`
	Provider      string    `json:"provider"`
	Amount        int       `json:"amount"`
	ReferenceMemo string    `json:"reference_memo"`
	Status        string    `json:"status"` // SUCCESS | FAILED
	CreatedAt     time.Time `json:"created_at"`
}

type PaymentRepository interface {
	GetByTransactionID(ctx context.Context, transactionID string) (*PaymentTransaction, error)
	CreateTransaction(ctx context.Context, tx *PaymentTransaction) error
}
