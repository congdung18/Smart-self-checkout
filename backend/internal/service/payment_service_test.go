package service_test

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"testing"
	"time"

	"smart-self-checkout/internal/domain"
	"smart-self-checkout/internal/service"
)

type mockPaymentRepo struct {
	txs map[string]*domain.PaymentTransaction
}

func newMockPaymentRepo() *mockPaymentRepo {
	return &mockPaymentRepo{txs: make(map[string]*domain.PaymentTransaction)}
}

func (m *mockPaymentRepo) ExistsByTransactionID(ctx context.Context, transactionID string) (bool, error) {
	_, ok := m.txs[transactionID]
	return ok, nil
}

func (m *mockPaymentRepo) CreateTransaction(ctx context.Context, tx *domain.PaymentTransaction) error {
	m.txs[tx.ID] = tx
	return nil
}

func TestPaymentService_WebhookWorkflow(t *testing.T) {
	ctx := context.Background()

	pRepo := &mockProductRepo{
		products: map[string]*domain.Product{
			"8934588012112": {
				Barcode: "8934588012112",
				Name:    "Trà Xanh Không Độ",
				Price:   10000,
				Stock:   100,
			},
		},
	}
	oRepo := newMockOrderRepo()
	oRepo.orders["ORD-123"] = &domain.Order{
		ID:          "ORD-123",
		CartID:      "CRT-1",
		TotalAmount: 20000,
		Status:      domain.StatusPending,
		CreatedAt:   time.Now(),
		ExpiresAt:   time.Now().Add(5 * time.Minute),
	}
	oRepo.items["ORD-123"] = []domain.OrderItem{
		{
			OrderID:     "ORD-123",
			Barcode:     "8934588012112",
			ProductName: "Trà Xanh Không Độ",
			UnitPrice:   10000,
			Quantity:    2,
			Subtotal:    20000,
		},
	}
	payRepo := newMockPaymentRepo()
	txMgr := &mockTxManager{}
	secret := "secret-key-32-chars-minimum-len"

	paySvc := service.NewPaymentService(oRepo, pRepo, payRepo, txMgr, secret)

	// 1. Verify HMAC Signature
	rawBody := []byte(`{"order_id":"ORD-123","amount":20000,"transaction_id":"TX-001"}`)
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write(rawBody)
	sig := hex.EncodeToString(mac.Sum(nil))

	if !paySvc.VerifySignature(rawBody, sig) {
		t.Errorf("expected signature to be valid")
	}
	if paySvc.VerifySignature(rawBody, "invalid-sig") {
		t.Errorf("expected signature to be invalid")
	}

	// 2. Process Webhook
	payload := service.WebhookPayload{
		OrderID:       "ORD-123",
		Amount:        20000,
		TransactionID: "TX-001",
	}
	exitToken, err := paySvc.ProcessWebhook(ctx, payload)
	if err != nil {
		t.Fatalf("ProcessWebhook failed: %v", err)
	}
	if exitToken == "" {
		t.Errorf("expected non-empty exit token")
	}

	// Order status should be PAID
	if oRepo.orders["ORD-123"].Status != domain.StatusPaid {
		t.Errorf("expected order PAID, got %s", oRepo.orders["ORD-123"].Status)
	}
	// Stock should be decremented from 100 to 98
	if pRepo.products["8934588012112"].Stock != 98 {
		t.Errorf("expected stock 98, got %d", pRepo.products["8934588012112"].Stock)
	}

	// 3. Idempotent Duplicate Webhook (Re-submitting same transaction_id)
	exitToken2, err := paySvc.ProcessWebhook(ctx, payload)
	if err != nil {
		t.Fatalf("Idempotent duplicate webhook failed: %v", err)
	}
	if exitToken2 == "" {
		t.Errorf("expected exit token on idempotent call")
	}
	// Stock must NOT be decremented again (still 98)
	if pRepo.products["8934588012112"].Stock != 98 {
		t.Errorf("expected stock still 98 after duplicate callback, got %d", pRepo.products["8934588012112"].Stock)
	}
}

func TestPaymentService_RejectCancelledOrExpiredOrder(t *testing.T) {
	ctx := context.Background()

	pRepo := &mockProductRepo{
		products: map[string]*domain.Product{
			"8934588012112": {
				Barcode: "8934588012112",
				Name:    "Trà Xanh Không Độ",
				Price:   10000,
				Stock:   100,
			},
		},
	}
	oRepo := newMockOrderRepo()
	oRepo.orders["ORD-CANCELLED"] = &domain.Order{
		ID:          "ORD-CANCELLED",
		CartID:      "CRT-1",
		TotalAmount: 10000,
		Status:      domain.StatusCancelled,
		CreatedAt:   time.Now(),
		ExpiresAt:   time.Now().Add(5 * time.Minute),
	}
	oRepo.orders["ORD-EXPIRED"] = &domain.Order{
		ID:          "ORD-EXPIRED",
		CartID:      "CRT-2",
		TotalAmount: 10000,
		Status:      domain.StatusPending,
		CreatedAt:   time.Now().Add(-10 * time.Minute),
		ExpiresAt:   time.Now().Add(-5 * time.Minute), // expired
	}

	payRepo := newMockPaymentRepo()
	txMgr := &mockTxManager{}
	paySvc := service.NewPaymentService(oRepo, pRepo, payRepo, txMgr, "secret-key-32-chars-minimum-len")

	// 1. Webhook for CANCELLED order must be rejected with ErrInvalidOrderState
	_, err := paySvc.ProcessWebhook(ctx, service.WebhookPayload{
		OrderID:       "ORD-CANCELLED",
		Amount:        10000,
		TransactionID: "TX-CANCELLED",
	})
	if !errors.Is(err, domain.ErrInvalidOrderState) {
		t.Fatalf("expected ErrInvalidOrderState for cancelled order, got %v", err)
	}

	// 2. Webhook for EXPIRED order must return ErrOrderExpired
	_, err = paySvc.ProcessWebhook(ctx, service.WebhookPayload{
		OrderID:       "ORD-EXPIRED",
		Amount:        10000,
		TransactionID: "TX-EXPIRED",
	})
	if err != domain.ErrOrderExpired {
		t.Fatalf("expected ErrOrderExpired for expired order, got %v", err)
	}

	// Stock must remain unchanged at 100
	if pRepo.products["8934588012112"].Stock != 100 {
		t.Errorf("expected stock 100, got %d", pRepo.products["8934588012112"].Stock)
	}
}

func TestPaymentService_DefaultVietQRProvider(t *testing.T) {
	ctx := context.Background()

	pRepo := &mockProductRepo{
		products: map[string]*domain.Product{
			"8934588012112": {
				Barcode: "8934588012112",
				Name:    "Trà Xanh Không Độ",
				Price:   10000,
				Stock:   100,
			},
		},
	}
	oRepo := newMockOrderRepo()
	oRepo.orders["ORD-VIETQR"] = &domain.Order{
		ID:          "ORD-VIETQR",
		CartID:      "CRT-VIETQR",
		TotalAmount: 10000,
		Status:      domain.StatusPending,
		CreatedAt:   time.Now(),
		ExpiresAt:   time.Now().Add(5 * time.Minute),
	}
	oRepo.items["ORD-VIETQR"] = []domain.OrderItem{
		{
			OrderID:     "ORD-VIETQR",
			Barcode:     "8934588012112",
			ProductName: "Trà Xanh Không Độ",
			UnitPrice:   10000,
			Quantity:    1,
			Subtotal:    10000,
		},
	}

	payRepo := newMockPaymentRepo()
	txMgr := &mockTxManager{}
	paySvc := service.NewPaymentService(oRepo, pRepo, payRepo, txMgr, "secret-key-32-chars-minimum-len")

	// Call webhook with standard Phase 1 payload
	token, err := paySvc.ProcessWebhook(ctx, service.WebhookPayload{
		OrderID:       "ORD-VIETQR",
		Amount:        10000,
		TransactionID: "VQR-TRANS-001",
	})
	if err != nil {
		t.Fatalf("ProcessWebhook failed: %v", err)
	}
	if token == "" {
		t.Fatalf("expected non-empty exit token")
	}

	// Verify that payment_transaction strictly records provider as VIETQR according to Phase 1 spec
	if payRepo.txs["VQR-TRANS-001"] == nil || payRepo.txs["VQR-TRANS-001"].Provider != domain.ProviderVietQR {
		t.Errorf("expected transaction provider VIETQR, got %v", payRepo.txs["VQR-TRANS-001"])
	}
}

func TestPaymentService_SeparateExitQRSecret(t *testing.T) {
	ctx := context.Background()
	pRepo := &mockProductRepo{
		products: map[string]*domain.Product{
			"8934588012112": {Barcode: "8934588012112", Name: "Trà Xanh", Price: 10000, Stock: 10},
		},
	}
	cRepo := newMockCartRepo()
	oRepo := newMockOrderRepo()
	oRepo.orders["ORD-SPLIT"] = &domain.Order{
		ID:          "ORD-SPLIT",
		CartID:      "CRT-SPLIT",
		TotalAmount: 10000,
		Status:      domain.StatusPending,
		CreatedAt:   time.Now(),
		ExpiresAt:   time.Now().Add(5 * time.Minute),
	}
	oRepo.items["ORD-SPLIT"] = []domain.OrderItem{
		{OrderID: "ORD-SPLIT", Barcode: "8934588012112", ProductName: "Trà Xanh", UnitPrice: 10000, Quantity: 1, Subtotal: 10000},
	}
	payRepo := newMockPaymentRepo()
	txMgr := &mockTxManager{}
	vietqr := &mockVietQRAdapter{}

	webhookSecret := "webhook-secret-only-for-hmac"
	exitQRSecret := "exit-qr-secret-for-security-gate"

	paySvc := service.NewPaymentService(
		oRepo, pRepo, payRepo, txMgr, webhookSecret,
		service.WithExitQRSecret(exitQRSecret),
	)
	orderSvc := service.NewOrderService(oRepo, cRepo, pRepo, vietqr, txMgr, exitQRSecret)

	webhookToken, err := paySvc.ProcessWebhook(ctx, service.WebhookPayload{
		OrderID:       "ORD-SPLIT",
		Amount:        10000,
		TransactionID: "TX-SPLIT-01",
	})
	if err != nil {
		t.Fatalf("ProcessWebhook failed: %v", err)
	}

	statusResp, err := orderSvc.GetStatus(ctx, "ORD-SPLIT")
	if err != nil {
		t.Fatalf("GetStatus failed: %v", err)
	}
	if statusResp.Receipt == nil || statusResp.Receipt.ExitQRPayload != webhookToken {
		t.Errorf("Exit QR mismatch between webhook (%s) and status (%v)", webhookToken, statusResp.Receipt)
	}
}
