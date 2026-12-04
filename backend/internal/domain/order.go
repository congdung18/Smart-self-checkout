package domain

import (
	"context"
	"time"
)

type OrderStatus string

const (
	StatusPending   OrderStatus = "PENDING"
	StatusPaid      OrderStatus = "PAID"
	StatusExpired   OrderStatus = "EXPIRED"
	StatusCancelled OrderStatus = "CANCELLED"
)

const (
	DefaultOrderIDPrefix        = "ORD"
	DefaultOrderTTL             = 5 * time.Minute
	DefaultTTLSweepInterval     = 30 * time.Second
	DefaultTTLSweepBatchSize    = 100
	DefaultMaxIdempotencyKeyLen = 128
)

type Order struct {
	ID             string      `json:"order_id"`
	CartID         string      `json:"cart_id"`
	IdempotencyKey string      `json:"-"`
	TotalAmount    int         `json:"total_amount"` // Integer VND
	Status         OrderStatus `json:"status"`
	CreatedAt      time.Time   `json:"created_at"`
	PaidAt         *time.Time  `json:"paid_at,omitempty"`
	ExpiresAt      time.Time   `json:"expires_at"` // created_at + configured OrderTTL
	Items          []OrderItem `json:"items,omitempty"`
}

type OrderItem struct {
	ID          int    `json:"id"`
	OrderID     string `json:"order_id"`
	Barcode     string `json:"barcode"`
	ProductName string `json:"product_name"` // Frozen snapshot
	UnitPrice   int    `json:"unit_price"`   // Frozen snapshot
	Quantity    int    `json:"quantity"`
	Subtotal    int    `json:"subtotal"`
}

type VietQRInfo struct {
	QRURL    string `json:"qr_url"`
	DeepLink string `json:"deep_link"`
}

type ReceiptInfo struct {
	ExitQRPayload string `json:"exit_qr_payload"`
}

type OrderStatusResponse struct {
	OrderID string       `json:"order_id"`
	Status  OrderStatus  `json:"status"`
	Receipt *ReceiptInfo `json:"receipt,omitempty"`
}

type CheckoutResult struct {
	OrderID     string      `json:"order_id"`
	Status      OrderStatus `json:"status"`
	TotalAmount int         `json:"total_amount"`
	VietQR      VietQRInfo  `json:"vietqr"`
	ExpiresAt   time.Time   `json:"expires_at"`
	IsReplay    bool        `json:"-"`
}

type OrderRepository interface {
	CreateOrder(ctx context.Context, order *Order, items []OrderItem) error
	GetByID(ctx context.Context, orderID string) (*Order, error)
	GetByIdempotencyKey(ctx context.Context, key string) (*Order, error)
	GetWithItems(ctx context.Context, orderID string) (*Order, []OrderItem, error)
	GetWithItemsForUpdate(ctx context.Context, orderID string) (*Order, []OrderItem, error)
	UpdateStatus(ctx context.Context, orderID string, status OrderStatus, paidAt *time.Time) error
	MarkExpiredIfPending(ctx context.Context, orderID string) (bool, error)
	GetExpiredPendingOrders(ctx context.Context, now time.Time, limit int) ([]*Order, error)
}
