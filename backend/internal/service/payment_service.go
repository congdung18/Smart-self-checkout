package service

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"smart-self-checkout/internal/domain"
	"smart-self-checkout/pkg/exitqr"
)

const (
	DefaultPaymentProvider = domain.ProviderVietQR
	defaultTxPrefix        = "TX-"
)

type WebhookPayload struct {
	OrderID       string `json:"order_id"`
	Amount        int    `json:"amount"`
	TransactionID string `json:"transaction_id"`
}

type FulfillPaymentParams struct {
	OrderID         string
	Amount          int
	SkipAmountCheck bool
	TransactionID   string
	Provider        string
}

type PaymentServiceOption func(*PaymentService)

func WithPaymentProvider(provider string) PaymentServiceOption {
	return func(s *PaymentService) {
		if provider != "" {
			s.provider = provider
		}
	}
}

// WithExitQRSecret cấu hình secret riêng để ký Exit QR (đồng bộ với OrderService.GetStatus)
func WithExitQRSecret(secret string) PaymentServiceOption {
	return func(s *PaymentService) {
		if secret != "" {
			s.exitQRSecret = secret
		}
	}
}

type PaymentService struct {
	orderRepo    domain.OrderRepository
	productRepo  domain.ProductRepository
	paymentRepo  domain.PaymentRepository
	txManager    domain.TxManager
	hmacSecret   string
	exitQRSecret string
	provider     string
}

func NewPaymentService(
	orderRepo domain.OrderRepository,
	productRepo domain.ProductRepository,
	paymentRepo domain.PaymentRepository,
	txManager domain.TxManager,
	hmacSecret string,
	opts ...PaymentServiceOption,
) *PaymentService {
	s := &PaymentService{
		orderRepo:    orderRepo,
		productRepo:  productRepo,
		paymentRepo:  paymentRepo,
		txManager:    txManager,
		hmacSecret:   hmacSecret,
		exitQRSecret: hmacSecret,
		provider:     DefaultPaymentProvider,
	}
	for _, opt := range opts {
		opt(s)
	}
	return s
}

// VerifySignature xác thực HMAC-SHA256 signature từ header X-Signature
func (s *PaymentService) VerifySignature(rawBody []byte, signature string) bool {
	mac := hmac.New(sha256.New, []byte(s.hmacSecret))
	mac.Write(rawBody)
	expectedSig := hex.EncodeToString(mac.Sum(nil))
	return hmac.Equal([]byte(expectedSig), []byte(signature))
}

// FulfillPayment là hàm lõi dùng chung để thực hiện thanh toán:
// 1. Kiểm tra lặp giao dịch (Idempotency check).
// 2. Khóa dòng đơn hàng (FOR UPDATE).
// 3. Trừ tồn kho nguyên tử (Atomic decrement).
// 4. Ghi nhận giao dịch vào payment_transactions.
// 5. Cập nhật trạng thái đơn hàng sang PAID.
// 6. Sinh chuỗi mã bảo mật Exit QR.
// Cả Webhook (bên thứ 3) và Mock Pay (demo) đều gọi qua hàm này.
func (s *PaymentService) FulfillPayment(ctx context.Context, params FulfillPaymentParams) (string, error) {
	params.TransactionID = strings.TrimSpace(params.TransactionID)
	if utf8.RuneCountInString(params.TransactionID) > domain.DefaultMaxTransactionIDLen {
		return "", domain.ErrInvalidTransactionID
	}

	var exitToken string
	var isExpired bool

	err := s.txManager.ExecTx(ctx, func(txCtx context.Context) error {
		// 1. Idempotency Check nếu có transaction_id và paymentRepo
		if params.TransactionID != "" && s.paymentRepo != nil {
			existingTx, err := s.paymentRepo.GetByTransactionID(txCtx, params.TransactionID)
			if err == nil {
				// Chặn replay transaction_id từ một đơn hàng khác
				if existingTx.OrderID != params.OrderID {
					return domain.ErrDuplicateCallback
				}
				// Callback lặp lại cho đúng đơn hàng -> chỉ cấp lại Exit QR khi đơn đã PAID
				order, err := s.orderRepo.GetByID(txCtx, params.OrderID)
				if err != nil {
					return err
				}
				if !params.SkipAmountCheck && order.TotalAmount != params.Amount {
					return domain.ErrInvalidAmount
				}
				if order.Status != domain.StatusPaid || order.PaidAt == nil {
					return fmt.Errorf("%w: transaction %s already recorded but order is in %s status", domain.ErrInvalidOrderState, params.TransactionID, order.Status)
				}
				exitToken = exitqr.GenerateExitToken(order.ID, *order.PaidAt, s.exitQRSecret)
				return nil
			}
			if !errors.Is(err, domain.ErrNotFound) {
				return err
			}
		}

		// 2. Kiểm tra đơn hàng với Row-Level Locking (FOR UPDATE)
		order, items, err := s.orderRepo.GetWithItemsForUpdate(txCtx, params.OrderID)
		if err != nil {
			return err
		}

		if order.Status == domain.StatusPaid {
			if !params.SkipAmountCheck && order.TotalAmount != params.Amount {
				return domain.ErrInvalidAmount
			}
			paidAt := time.Now()
			if order.PaidAt != nil {
				paidAt = *order.PaidAt
			}
			exitToken = exitqr.GenerateExitToken(order.ID, paidAt, s.exitQRSecret)
			return nil
		}

		if order.Status == domain.StatusExpired {
			return domain.ErrOrderExpired
		}

		if order.Status == domain.StatusPending && time.Now().After(order.ExpiresAt) {
			isExpired = true
			_, err := s.orderRepo.MarkExpiredIfPending(txCtx, order.ID)
			return err
		}

		if order.Status != domain.StatusPending {
			return fmt.Errorf("%w: cannot process payment for order in %s status", domain.ErrInvalidOrderState, order.Status)
		}

		if !params.SkipAmountCheck && order.TotalAmount != params.Amount {
			return domain.ErrInvalidAmount
		}

		now := time.Now()
		provider := params.Provider
		if provider == "" {
			provider = s.provider
		}
		txID := params.TransactionID
		if txID == "" {
			txID = fmt.Sprintf("%s%s-%d", defaultTxPrefix, order.ID, now.Unix())
		}

		// 3. Ghi nhận payment_transaction để lưu vết đối soát
		if s.paymentRepo != nil {
			txRecord := &domain.PaymentTransaction{
				ID:            txID,
				OrderID:       order.ID,
				Provider:      provider,
				Amount:        order.TotalAmount,
				ReferenceMemo: order.ID,
				Status:        domain.PaymentStatusSuccess,
				CreatedAt:     now,
			}
			if err := s.paymentRepo.CreateTransaction(txCtx, txRecord); err != nil {
				return err
			}
		}

		// 4. Trừ tồn kho nguyên tử theo thứ tự barcode tăng dần để tránh deadlock
		sortedItems := append([]domain.OrderItem(nil), items...)
		sort.Slice(sortedItems, func(i, j int) bool {
			return sortedItems[i].Barcode < sortedItems[j].Barcode
		})
		for _, it := range sortedItems {
			if err := s.productRepo.DecrementStock(txCtx, it.Barcode, it.Quantity); err != nil {
				return fmt.Errorf("decrement stock error for %s: %w", it.Barcode, err)
			}
		}

		// 5. Cập nhật order status sang PAID
		if err := s.orderRepo.UpdateStatus(txCtx, order.ID, domain.StatusPaid, &now); err != nil {
			return err
		}

		// 6. Sinh Exit QR
		exitToken = exitqr.GenerateExitToken(order.ID, now, s.exitQRSecret)
		return nil
	})

	if err != nil {
		return "", err
	}
	if isExpired {
		return "", domain.ErrOrderExpired
	}

	return exitToken, nil
}

// ProcessWebhook tiếp nhận và xử lý webhook ngân hàng (theo đặc tả Phase 1: provider = VIETQR)
func (s *PaymentService) ProcessWebhook(ctx context.Context, payload WebhookPayload) (string, error) {
	return s.FulfillPayment(ctx, FulfillPaymentParams{
		OrderID:       payload.OrderID,
		Amount:        payload.Amount,
		TransactionID: payload.TransactionID,
		Provider:      s.provider,
	})
}
