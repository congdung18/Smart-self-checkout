package service

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"smart-self-checkout/internal/domain"
	"smart-self-checkout/pkg/exitqr"
)

type VietQRAdapter interface {
	Generate(orderID string, amount int) (*domain.VietQRInfo, error)
}

type PaymentFulfiller interface {
	FulfillPayment(ctx context.Context, params FulfillPaymentParams) (string, error)
}

type OrderServiceOption func(*OrderService)

// WithOrderTTL tùy biến thời hạn thanh toán (TTL) của đơn hàng
func WithOrderTTL(ttl time.Duration) OrderServiceOption {
	return func(s *OrderService) {
		if ttl > 0 {
			s.ttl = ttl
		}
	}
}

// WithOrderIDPrefix tùy biến tiền tố mã đơn hàng
func WithOrderIDPrefix(prefix string) OrderServiceOption {
	return func(s *OrderService) {
		if trimmed := strings.TrimSpace(prefix); trimmed != "" {
			s.orderIDPrefix = trimmed
		}
	}
}

type OrderService struct {
	checkoutItemLimit int
	checkoutStoreID   string
	orderRepo         domain.OrderRepository
	cartRepo          domain.CartRepository
	productRepo       domain.ProductRepository
	vietqr            VietQRAdapter
	txManager         domain.TxManager
	hmacSecret        string
	ttl               time.Duration
	orderIDPrefix     string
	paymentRepo       domain.PaymentRepository
	paymentFulfiller  PaymentFulfiller
}

// WithExitCheckout restricts new orders to the store and capacity of the enabled simulator.
func WithExitCheckout(storeID string, limit int) OrderServiceOption {
	return func(s *OrderService) {
		s.checkoutStoreID = storeID
		s.checkoutItemLimit = limit
	}
}

// WithPaymentRepo tùy biến repository quản lý giao dịch thanh toán
func WithPaymentRepo(repo domain.PaymentRepository) OrderServiceOption {
	return func(s *OrderService) {
		s.paymentRepo = repo
	}
}

// WithPaymentFulfiller ủy thác xử lý thanh toán cho PaymentService dùng chung
func WithPaymentFulfiller(fulfiller PaymentFulfiller) OrderServiceOption {
	return func(s *OrderService) {
		s.paymentFulfiller = fulfiller
	}
}

func NewOrderService(
	orderRepo domain.OrderRepository,
	cartRepo domain.CartRepository,
	productRepo domain.ProductRepository,
	vietqr VietQRAdapter,
	txManager domain.TxManager,
	hmacSecret string,
	opts ...OrderServiceOption,
) *OrderService {
	s := &OrderService{
		orderRepo:     orderRepo,
		cartRepo:      cartRepo,
		productRepo:   productRepo,
		vietqr:        vietqr,
		txManager:     txManager,
		hmacSecret:    hmacSecret,
		ttl:           domain.DefaultOrderTTL,
		orderIDPrefix: domain.DefaultOrderIDPrefix,
	}
	for _, opt := range opts {
		opt(s)
	}
	return s
}

const (
	defaultOrderRandomBytes = 4
	simulatedTxPrefix       = "SIM-"
)

func (s *OrderService) generateOrderID() string {
	b := make([]byte, defaultOrderRandomBytes)
	_, _ = rand.Read(b)
	now := time.Now()
	return fmt.Sprintf("%s-%s-%s", s.orderIDPrefix, now.Format("20060102"), hex.EncodeToString(b))
}

// Checkout tạo đơn hàng PENDING với TTL có thể cấu hình. Không trừ tồn kho
func (s *OrderService) Checkout(ctx context.Context, cartID, idempotencyKey string) (*domain.CheckoutResult, error) {
	idempotencyKey = strings.TrimSpace(idempotencyKey)
	if utf8.RuneCountInString(idempotencyKey) > domain.DefaultMaxIdempotencyKeyLen {
		return nil, domain.ErrInvalidIdempotencyKey
	}

	// Fast-path cho request retry có Idempotency-Key
	if idempotencyKey != "" {
		existingOrder, err := s.orderRepo.GetByIdempotencyKey(ctx, idempotencyKey)
		if err == nil {
			return s.buildCheckoutReplayResult(existingOrder, cartID)
		}
		if !errors.Is(err, domain.ErrOrderNotFound) {
			return nil, err
		}
	}

	var resultOrder *domain.Order
	var isReplay bool

	err := s.txManager.ExecTx(ctx, func(txCtx context.Context) error {
		// Khóa dòng cart bằng FOR UPDATE để tuần tự hóa các request checkout đồng thời
		summary, err := s.cartRepo.GetCartSummaryForUpdate(txCtx, cartID)
		if err != nil {
			return err
		}

		// Kiểm tra lại Idempotency-Key bên trong transaction sau khi đã giữ khóa
		if idempotencyKey != "" {
			existingOrder, err := s.orderRepo.GetByIdempotencyKey(txCtx, idempotencyKey)
			if err == nil {
				if existingOrder.CartID != cartID {
					return domain.ErrIdempotencyKeyConflict
				}
				resultOrder = existingOrder
				isReplay = true
				return nil
			}
			if !errors.Is(err, domain.ErrOrderNotFound) {
				return err
			}
		}

		if s.checkoutStoreID != "" && summary.StoreID != s.checkoutStoreID {
			return domain.ErrExitStore
		}
		if summary.Status == domain.CartStatusCheckedOut {
			return domain.ErrCartCheckedOut
		}
		if summary.Status == domain.CartStatusAbandoned {
			return domain.ErrCartAbandoned
		}
		if len(summary.Items) == 0 {
			return domain.ErrCartEmpty
		}
		remaining := s.checkoutItemLimit
		for _, it := range summary.Items {
			if !it.IsActive {
				return domain.ErrProductInactive
			}
			if s.checkoutItemLimit > 0 {
				if it.Quantity > remaining {
					return domain.ErrCartItemLimit
				}
				remaining -= it.Quantity
			}
		}

		now := time.Now()
		orderID := s.generateOrderID()
		expiresAt := now.Add(s.ttl)

		orderItems := make([]domain.OrderItem, len(summary.Items))
		for i, it := range summary.Items {
			orderItems[i] = domain.OrderItem{
				OrderID:     orderID,
				Barcode:     it.Barcode,
				ProductName: it.Name,
				UnitPrice:   it.UnitPrice,
				Quantity:    it.Quantity,
				Subtotal:    it.Subtotal,
			}
		}

		order := &domain.Order{
			ID:             orderID,
			CartID:         cartID,
			IdempotencyKey: idempotencyKey,
			TotalAmount:    summary.TotalAmount,
			Status:         domain.StatusPending,
			CreatedAt:      now,
			ExpiresAt:      expiresAt,
			Items:          orderItems,
		}

		if err := s.orderRepo.CreateOrder(txCtx, order, orderItems); err != nil {
			return err
		}
		// Đánh dấu giỏ hàng CHECKED_OUT chỉ khi đang ACTIVE
		if err := s.cartRepo.MarkCartCheckedOut(txCtx, cartID); err != nil {
			return err
		}

		resultOrder = order
		return nil
	})
	if err != nil {
		return nil, err
	}

	qrInfo, err := s.vietqr.Generate(resultOrder.ID, resultOrder.TotalAmount)
	if err != nil {
		return nil, fmt.Errorf("generate vietqr error: %w", err)
	}

	return &domain.CheckoutResult{
		OrderID:     resultOrder.ID,
		Status:      resultOrder.Status,
		TotalAmount: resultOrder.TotalAmount,
		VietQR:      *qrInfo,
		ExpiresAt:   resultOrder.ExpiresAt,
		IsReplay:    isReplay,
	}, nil
}

func (s *OrderService) buildCheckoutReplayResult(existingOrder *domain.Order, cartID string) (*domain.CheckoutResult, error) {
	if existingOrder.CartID != cartID {
		return nil, domain.ErrIdempotencyKeyConflict
	}
	qrInfo, err := s.vietqr.Generate(existingOrder.ID, existingOrder.TotalAmount)
	if err != nil {
		return nil, fmt.Errorf("generate vietqr error: %w", err)
	}
	return &domain.CheckoutResult{
		OrderID:     existingOrder.ID,
		Status:      existingOrder.Status,
		TotalAmount: existingOrder.TotalAmount,
		VietQR:      *qrInfo,
		ExpiresAt:   existingOrder.ExpiresAt,
		IsReplay:    true,
	}, nil
}

// GetStatus thực hiện lazy expiration check (NOW() > expires_at -> EXPIRED)
func (s *OrderService) GetStatus(ctx context.Context, orderID string) (*domain.OrderStatusResponse, error) {
	order, err := s.orderRepo.GetByID(ctx, orderID)
	if err != nil {
		return nil, err
	}

	// Lazy TTL check nguyên tử: chỉ chuyển EXPIRED nếu đơn vẫn đang PENDING
	if order.Status == domain.StatusPending && time.Now().After(order.ExpiresAt) {
		updated, err := s.orderRepo.MarkExpiredIfPending(ctx, orderID)
		if err == nil && updated {
			order.Status = domain.StatusExpired
		} else if fresh, getErr := s.orderRepo.GetByID(ctx, orderID); getErr == nil {
			order = fresh
		}
	}

	resp := &domain.OrderStatusResponse{
		OrderID: order.ID,
		Status:  order.Status,
	}

	if order.Status == domain.StatusPaid && order.PaidAt != nil {
		token := exitqr.GenerateExitToken(order.ID, *order.PaidAt, s.hmacSecret)
		resp.Receipt = &domain.ReceiptInfo{
			ExitQRPayload: token,
		}
	}

	return resp, nil
}

func (s *OrderService) CancelOrder(ctx context.Context, orderID string) error {
	var isExpired bool
	err := s.txManager.ExecTx(ctx, func(txCtx context.Context) error {
		order, _, err := s.orderRepo.GetWithItemsForUpdate(txCtx, orderID)
		if err != nil {
			return err
		}
		if order.Status != domain.StatusPending {
			return fmt.Errorf("%w: cannot cancel order in %s status", domain.ErrInvalidOrderState, order.Status)
		}
		if time.Now().After(order.ExpiresAt) {
			isExpired = true
			return s.orderRepo.UpdateStatus(txCtx, orderID, domain.StatusExpired, nil)
		}
		return s.orderRepo.UpdateStatus(txCtx, orderID, domain.StatusCancelled, nil)
	})
	if err != nil {
		return err
	}
	if isExpired {
		return domain.ErrOrderExpired
	}
	return nil
}

// SimulatePayment hỗ trợ classroom demo bypass (POST /orders/{id}/pay)
// Tái sử dụng hàm dùng chung FulfillPayment từ PaymentService
func (s *OrderService) SimulatePayment(ctx context.Context, orderID string) (*domain.OrderStatusResponse, error) {
	fulfiller := s.paymentFulfiller
	if fulfiller == nil {
		fulfiller = NewPaymentService(s.orderRepo, s.productRepo, s.paymentRepo, s.txManager, s.hmacSecret)
	}

	exitToken, err := fulfiller.FulfillPayment(ctx, FulfillPaymentParams{
		OrderID:         orderID,
		Amount:          0,
		SkipAmountCheck: true,
		TransactionID:   simulatedTxPrefix + orderID,
		Provider:        domain.ProviderSimulated,
	})
	if err != nil {
		return nil, err
	}

	return &domain.OrderStatusResponse{
		OrderID: orderID,
		Status:  domain.StatusPaid,
		Receipt: &domain.ReceiptInfo{
			ExitQRPayload: exitToken,
		},
	}, nil
}
