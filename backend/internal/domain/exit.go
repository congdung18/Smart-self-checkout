package domain

import (
	"context"
	"errors"
	"time"
)

const (
	ExitMatch      = "MATCH"
	ExitMismatch   = "MISMATCH"
	ExitMissing    = "MISSING"
	ExitExcess     = "EXCESS"
	ExitUnexpected = "UNEXPECTED"
)

var (
	ErrExitRequest     = errors.New("INVALID_REQUEST")
	ErrExitQR          = errors.New("INVALID_EXIT_QR")
	ErrExitStore       = errors.New("STORE_MISMATCH")
	ErrExitUnpaid      = errors.New("ORDER_NOT_PAID")
	ErrExitExpired     = errors.New("EXIT_QR_EXPIRED")
	ErrScanDeadline    = errors.New("SCAN_DEADLINE_EXCEEDED")
	ErrExitConflict    = errors.New("IDEMPOTENCY_CONFLICT")
	ErrExitUnavailable = errors.New("SERVICE_UNAVAILABLE")
)

type ExitConfirmed struct{ At time.Time }

func (*ExitConfirmed) Error() string { return "EXIT_ALREADY_CONFIRMED" }

type ExitScanLimitError struct{ Limit int }

func (*ExitScanLimitError) Error() string { return ErrExitRequest.Error() }
func (*ExitScanLimitError) Unwrap() error { return ErrExitRequest }

type ExitProduct struct {
	Barcode string `json:"barcode"`
	Name    string `json:"name"`
}

type ExitOrder struct {
	ID, StoreID string
	Status      OrderStatus
	PaidAt      *time.Time
}

type ExitPreview struct {
	OrderID    string    `json:"order_id"`
	ExpiresAt  time.Time `json:"exit_expires_at"`
	ServerTime time.Time `json:"-"`
	MaxItems   int       `json:"-"`
}

type ScanStart struct {
	Token     string    `json:"scan_token"`
	StartedAt time.Time `json:"-"`
	FinishBy  time.Time `json:"finish_by"`
	MaxItems  int       `json:"-"`
}

type ComparisonRow struct {
	Barcode     string  `json:"barcode"`
	ProductName *string `json:"product_name"`
	Expected    int     `json:"expected"`
	Scanned     int     `json:"scanned"`
	Delta       int     `json:"delta"`
	Status      string  `json:"status"`
}

type ExitAttempt struct {
	ID         string          `json:"attempt_id"`
	OrderID    string          `json:"order_id"`
	CheckedAt  time.Time       `json:"checked_at"`
	Result     string          `json:"result"`
	Comparison []ComparisonRow `json:"comparison"`
	Barcodes   []string        `json:"-"`
}

type ExitRepository interface {
	ServerTime(context.Context) (time.Time, error)
	ActiveProducts(context.Context) ([]ExitProduct, error)
	ExitOrder(ctx context.Context, orderID string, lock bool) (ExitOrder, error)
	ExitState(ctx context.Context, orderID string) (now time.Time, confirmedAt *time.Time, err error)
	FindAttempt(ctx context.Context, key string) (*ExitAttempt, error)
	PaidUnitCount(ctx context.Context, orderID string) (int, error)
	ItemCounts(ctx context.Context, orderID string, scans []string) ([]ComparisonRow, error)
	InsertAttempt(ctx context.Context, key string, attempt *ExitAttempt) error
}
