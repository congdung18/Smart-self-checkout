package http

import (
	"context"

	"smart-self-checkout/internal/domain"
	"smart-self-checkout/internal/service"
)

// CartService định nghĩa giao diện use case cho CartHandler
type CartService interface {
	CreateCart(ctx context.Context, storeID string) (*domain.CartSummary, error)
	AddItem(ctx context.Context, cartID, barcode string, quantity int) (*domain.CartSummary, error)
	UpdateItemQuantity(ctx context.Context, cartID, barcode string, quantity int) (*domain.CartSummary, error)
	RemoveItem(ctx context.Context, cartID, barcode string) (*domain.CartSummary, error)
	AbandonCart(ctx context.Context, cartID string) error
}

// OrderService định nghĩa giao diện use case cho OrderHandler
type OrderService interface {
	Checkout(ctx context.Context, cartID, idempotencyKey string) (*domain.CheckoutResult, error)
	GetStatus(ctx context.Context, orderID string) (*domain.OrderStatusResponse, error)
	CancelOrder(ctx context.Context, orderID string) error
	SimulatePayment(ctx context.Context, orderID string) (*domain.OrderStatusResponse, error)
}

// PaymentService định nghĩa giao diện use case cho WebhookHandler
type PaymentService interface {
	VerifySignature(rawBody []byte, signature string) bool
	ProcessWebhook(ctx context.Context, payload service.WebhookPayload) (string, error)
}
