package service

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"time"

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
		if prefix != "" {
			s.orderIDPrefix = prefix
		}
	}
}

type OrderService struct {
	orderRepo        domain.OrderRepository
	cartRepo         domain.CartRepository
	productRepo      domain.ProductRepository
	vietqr           VietQRAdapter
	txManager        domain.TxManager
	hmacSecret       string
	ttl              time.Duration
	orderIDPrefix    string
	paymentRepo      domain.PaymentRepository
	paymentFulfiller PaymentFulfiller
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

func (s *OrderService) generateOrderID() string {
	b := make([]byte, 4)
	_, _ = rand.Read(b)
	now := time.Now()
	return fmt.Sprintf("%s-%s-%s", s.orderIDPrefix, now.Format("20060102"), hex.EncodeToString(b))
}

// Checkout tạo đơn hàng PENDING với TTL có thể cấu hình. Không trừ tồn kho
func (s *OrderService) Checkout(ctx context.Context, cartID, idempotencyKey string) (*domain.CheckoutResult, error) {
	idempotencyKey = strings.TrimSpace(idempotencyKey)
	if len(idempotencyKey) > domain.DefaultMaxIdempotencyKeyLen {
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

		if summary.Status == domain.CartStatusCheckedOut {
			return domain.ErrCartCheckedOut
		}
		if summary.Status == domain.CartStatusAbandoned {
			return domain.ErrCartAbandoned
		}
		if len(summary.Items) == 0 {
			return domain.ErrCartEmpty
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

	// Lazy TTL check
	if order.Status == domain.StatusPending && time.Now().After(order.ExpiresAt) {
		_ = s.orderRepo.UpdateStatus(ctx, orderID, domain.StatusExpired, nil)
		order.Status = domain.StatusExpired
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
	return s.txManager.ExecTx(ctx, func(txCtx context.Context) error {
		order, _, err := s.orderRepo.GetWithItemsForUpdate(txCtx, orderID)
		if err != nil {
			return err
		}
		if order.Status != domain.StatusPending {
			return fmt.Errorf("%w: cannot cancel order in %s status", domain.ErrInvalidOrderState, order.Status)
		}
		if time.Now().After(order.ExpiresAt) {
			_ = s.orderRepo.UpdateStatus(txCtx, orderID, domain.StatusExpired, nil)
			return domain.ErrOrderExpired
		}
		return s.orderRepo.UpdateStatus(txCtx, orderID, domain.StatusCancelled, nil)
	})
}

// SimulatePayment hỗ trợ classroom demo bypass (POST /orders/{id}/pay)
// Tái sử dụng hàm dùng chung FulfillPayment từ PaymentService
func (s *OrderService) SimulatePayment(ctx context.Context, orderID string) (*domain.OrderStatusResponse, error) {
	var exitToken string
	var err error

	if s.paymentFulfiller != nil {
		exitToken, err = s.paymentFulfiller.FulfillPayment(ctx, FulfillPaymentParams{
			OrderID:       orderID,
			Amount:        0, // demo simulation không bắt buộc check số tiền
			TransactionID: fmt.Sprintf("SIM-%s", orderID),
			Provider:      domain.ProviderSimulated,
		})
	} else {
		now := time.Now()
		err = s.txManager.ExecTx(ctx, func(txCtx context.Context) error {
			order, items, err := s.orderRepo.GetWithItemsForUpdate(txCtx, orderID)
			if err != nil {
				return err
			}

			if order.Status == domain.StatusPaid {
				return nil
			}

			if order.Status == domain.StatusExpired || time.Now().After(order.ExpiresAt) {
				return domain.ErrOrderExpired
			}

			if order.Status != domain.StatusPending {
				return fmt.Errorf("%w: cannot pay order in %s status", domain.ErrInvalidOrderState, order.Status)
			}

			for _, it := range items {
				if err := s.productRepo.DecrementStock(txCtx, it.Barcode, it.Quantity); err != nil {
					return err
				}
			}

			if s.paymentRepo != nil {
				txRecord := &domain.PaymentTransaction{
					ID:            fmt.Sprintf("SIM-%s", orderID),
					OrderID:       orderID,
					Provider:      domain.ProviderSimulated,
					Amount:        order.TotalAmount,
					ReferenceMemo: orderID,
					Status:        domain.PaymentStatusSuccess,
					CreatedAt:     now,
				}
				_ = s.paymentRepo.CreateTransaction(txCtx, txRecord)
			}

			return s.orderRepo.UpdateStatus(txCtx, orderID, domain.StatusPaid, &now)
		})
		if err == nil {
			exitToken = exitqr.GenerateExitToken(orderID, now, s.hmacSecret)
		}
	}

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
