package domain

import (
	"context"
	"time"
)

type CartStatus string

const (
	CartStatusActive     CartStatus = "ACTIVE"
	CartStatusAbandoned  CartStatus = "ABANDONED"
	CartStatusCheckedOut CartStatus = "CHECKED_OUT"
)

const (
	DefaultCartIDPrefix  = "CRT"
	DefaultStoreID       = "STORE-01"
	DefaultMaxStoreIDLen = 32
)

type Cart struct {
	ID        string     `json:"cart_id"`
	StoreID   string     `json:"store_id"`
	Status    CartStatus `json:"status"`
	CreatedAt time.Time  `json:"created_at"`
}

type CartItem struct {
	CartID    string `json:"cart_id"`
	Barcode   string `json:"barcode"`
	Name      string `json:"name"`
	UnitPrice int    `json:"unit_price"` // Integer VND
	Quantity  int    `json:"quantity"`
	Subtotal  int    `json:"subtotal"` // unit_price * quantity
	ImageURL  string `json:"image_url,omitempty"`
	IsActive  bool   `json:"-"`
}

type CartSummary struct {
	CartID      string     `json:"cart_id"`
	StoreID     string     `json:"store_id"`
	Status      CartStatus `json:"status"`
	Items       []CartItem `json:"items"`
	TotalAmount int        `json:"total_amount"` // Integer VND
}

type CartRepository interface {
	CreateCart(ctx context.Context, storeID string) (*Cart, error)
	GetCart(ctx context.Context, cartID string) (*Cart, error)
	GetCartSummary(ctx context.Context, cartID string) (*CartSummary, error)
	GetCartSummaryForUpdate(ctx context.Context, cartID string) (*CartSummary, error)
	AddItem(ctx context.Context, cartID string, barcode string, quantity int) error
	UpdateItemQuantity(ctx context.Context, cartID string, barcode string, quantity int) error
	RemoveItem(ctx context.Context, cartID string, barcode string) error
	UpdateCartStatus(ctx context.Context, cartID string, status CartStatus) error
	MarkCartCheckedOut(ctx context.Context, cartID string) error
	MarkCartAbandoned(ctx context.Context, cartID string) error
}
