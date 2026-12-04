package service_test

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"sync"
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

func seedOrder(oRepo *mockOrderRepo, id, cartID string, total int, status domain.OrderStatus, ttlOffset time.Duration, items ...domain.OrderItem) {
	now := time.Now()
	oRepo.orders[id] = &domain.Order{
		ID: id, CartID: cartID, TotalAmount: total, Status: status,
		CreatedAt: now.Add(-10 * time.Minute), ExpiresAt: now.Add(ttlOffset),
	}
	if len(items) > 0 {
		oRepo.items[id] = items
	}
}

func defaultTestProducts() *mockProductRepo {
	return &mockProductRepo{
		products: map[string]*domain.Product{
			"8934588012112": {Barcode: "8934588012112", Name: "Trà Xanh Không Độ", Price: 10000, Stock: 100, IsActive: true},
		},
	}
}

func (m *mockPaymentRepo) GetByTransactionID(ctx context.Context, transactionID string) (*domain.PaymentTransaction, error) {
	if tx, ok := m.txs[transactionID]; ok {
		copyTx := *tx
		return &copyTx, nil
	}
	return nil, domain.ErrNotFound
}

func (m *mockPaymentRepo) CreateTransaction(ctx context.Context, tx *domain.PaymentTransaction) error {
	if _, exists := m.txs[tx.ID]; exists {
		return domain.ErrDuplicateCallback
	}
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
	pRepo := defaultTestProducts()
	oRepo := newMockOrderRepo()
	seedOrder(oRepo, "ORD-CANCELLED", "CRT-1", 10000, domain.StatusCancelled, 5*time.Minute)
	seedOrder(oRepo, "ORD-EXPIRED", "CRT-2", 10000, domain.StatusPending, -5*time.Minute)

	paySvc := service.NewPaymentService(oRepo, pRepo, newMockPaymentRepo(), &mockTxManager{}, "secret-key-32-chars-minimum-len")

	for _, tc := range []struct {
		name    string
		payload service.WebhookPayload
		wantErr error
	}{
		{"cancelled order", service.WebhookPayload{OrderID: "ORD-CANCELLED", Amount: 10000, TransactionID: "TX-CANCELLED"}, domain.ErrInvalidOrderState},
		{"expired order", service.WebhookPayload{OrderID: "ORD-EXPIRED", Amount: 10000, TransactionID: "TX-EXPIRED"}, domain.ErrOrderExpired},
		{"tx_id > 64 chars", service.WebhookPayload{OrderID: "ORD-1", Amount: 10000, TransactionID: strings.Repeat("T", domain.DefaultMaxTransactionIDLen+1)}, domain.ErrInvalidTransactionID},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := paySvc.ProcessWebhook(ctx, tc.payload); !errors.Is(err, tc.wantErr) {
				t.Fatalf("expected %v, got %v", tc.wantErr, err)
			}
		})
	}
	if pRepo.products["8934588012112"].Stock != 100 {
		t.Errorf("expected stock 100, got %d", pRepo.products["8934588012112"].Stock)
	}
}

func TestPaymentService_DefaultVietQRProvider(t *testing.T) {
	ctx := context.Background()
	pRepo := defaultTestProducts()
	oRepo := newMockOrderRepo()
	seedOrder(oRepo, "ORD-VIETQR", "CRT-VIETQR", 10000, domain.StatusPending, 5*time.Minute,
		domain.OrderItem{OrderID: "ORD-VIETQR", Barcode: "8934588012112", ProductName: "Trà Xanh Không Độ", UnitPrice: 10000, Quantity: 1, Subtotal: 10000})

	payRepo := newMockPaymentRepo()
	paySvc := service.NewPaymentService(oRepo, pRepo, payRepo, &mockTxManager{}, "secret-key-32-chars-minimum-len")

	token, err := paySvc.ProcessWebhook(ctx, service.WebhookPayload{OrderID: "ORD-VIETQR", Amount: 10000, TransactionID: "VQR-TRANS-001"})
	if err != nil || token == "" {
		t.Fatalf("ProcessWebhook failed: err=%v token=%q", err, token)
	}
	if payRepo.txs["VQR-TRANS-001"] == nil || payRepo.txs["VQR-TRANS-001"].Provider != domain.ProviderVietQR {
		t.Errorf("expected transaction provider VIETQR, got %v", payRepo.txs["VQR-TRANS-001"])
	}
}

func TestPaymentService_SeparateExitQRSecret(t *testing.T) {
	ctx := context.Background()
	pRepo := defaultTestProducts()
	oRepo := newMockOrderRepo()
	seedOrder(oRepo, "ORD-SPLIT", "CRT-SPLIT", 10000, domain.StatusPending, 5*time.Minute,
		domain.OrderItem{OrderID: "ORD-SPLIT", Barcode: "8934588012112", ProductName: "Trà Xanh", UnitPrice: 10000, Quantity: 1, Subtotal: 10000})

	txMgr := &mockTxManager{}
	webhookSecret, exitQRSecret := "webhook-secret-only-for-hmac", "exit-qr-secret-for-security-gate"
	paySvc := service.NewPaymentService(oRepo, pRepo, newMockPaymentRepo(), txMgr, webhookSecret, service.WithExitQRSecret(exitQRSecret))
	orderSvc := service.NewOrderService(oRepo, newMockCartRepo(), pRepo, &mockVietQRAdapter{}, txMgr, exitQRSecret)

	webhookToken, err := paySvc.ProcessWebhook(ctx, service.WebhookPayload{OrderID: "ORD-SPLIT", Amount: 10000, TransactionID: "TX-SPLIT-01"})
	if err != nil {
		t.Fatalf("ProcessWebhook failed: %v", err)
	}
	statusResp, err := orderSvc.GetStatus(ctx, "ORD-SPLIT")
	if err != nil || statusResp.Receipt == nil || statusResp.Receipt.ExitQRPayload != webhookToken {
		t.Errorf("Exit QR mismatch between webhook (%s) and status (%v), err=%v", webhookToken, statusResp, err)
	}
}

func TestPaymentService_CrossOrderTransactionReplayRejected(t *testing.T) {
	ctx := context.Background()
	pRepo := defaultTestProducts()
	oRepo := newMockOrderRepo()
	seedOrder(oRepo, "ORD-A", "CRT-A", 10000, domain.StatusPending, 5*time.Minute,
		domain.OrderItem{OrderID: "ORD-A", Barcode: "8934588012112", ProductName: "Trà Xanh", UnitPrice: 10000, Quantity: 1, Subtotal: 10000})
	seedOrder(oRepo, "ORD-B", "CRT-B", 10000, domain.StatusPending, 5*time.Minute,
		domain.OrderItem{OrderID: "ORD-B", Barcode: "8934588012112", ProductName: "Trà Xanh", UnitPrice: 10000, Quantity: 1, Subtotal: 10000})

	paySvc := service.NewPaymentService(oRepo, pRepo, newMockPaymentRepo(), &mockTxManager{}, "secret-key-32-chars-minimum-len")
	if tokenA, err := paySvc.ProcessWebhook(ctx, service.WebhookPayload{OrderID: "ORD-A", Amount: 10000, TransactionID: "TX-SHARED-01"}); err != nil || tokenA == "" {
		t.Fatalf("expected ORD-A payment to succeed, got err=%v", err)
	}

	tokenB, err := paySvc.ProcessWebhook(ctx, service.WebhookPayload{OrderID: "ORD-B", Amount: 10000, TransactionID: "TX-SHARED-01"})
	if !errors.Is(err, domain.ErrDuplicateCallback) || tokenB != "" || oRepo.orders["ORD-B"].Status != domain.StatusPending {
		t.Fatalf("expected ErrDuplicateCallback with empty token and PENDING ORD-B, got err=%v token=%q status=%s", err, tokenB, oRepo.orders["ORD-B"].Status)
	}
}

func TestPaymentService_EdgeCases(t *testing.T) {
	ctx := context.Background()
	pRepo := &mockProductRepo{
		products: map[string]*domain.Product{
			"8934588012112": {Barcode: "8934588012112", Name: "Trà Xanh", Price: 10000, Stock: 10},
		},
	}
	oRepo := newMockOrderRepo()
	oRepo.orders["ORD-AMT"] = &domain.Order{
		ID: "ORD-AMT", CartID: "CRT-AMT", TotalAmount: 20000, Status: domain.StatusPending,
		CreatedAt: time.Now(), ExpiresAt: time.Now().Add(5 * time.Minute),
	}
	oRepo.items["ORD-AMT"] = []domain.OrderItem{{OrderID: "ORD-AMT", Barcode: "8934588012112", ProductName: "Trà Xanh", UnitPrice: 10000, Quantity: 2, Subtotal: 20000}}

	oRepo.orders["ORD-CORRUPT"] = &domain.Order{
		ID: "ORD-CORRUPT", CartID: "CRT-C", TotalAmount: 10000, Status: domain.StatusPending,
		CreatedAt: time.Now(), ExpiresAt: time.Now().Add(5 * time.Minute),
	}
	oRepo.items["ORD-CORRUPT"] = []domain.OrderItem{{OrderID: "ORD-CORRUPT", Barcode: "8934588012112", ProductName: "Trà Xanh", UnitPrice: 10000, Quantity: 1, Subtotal: 10000}}

	payRepo := newMockPaymentRepo()
	// Simulate an existing transaction record for ORD-CORRUPT while order is still PENDING (inconsistent state)
	payRepo.txs["TX-ORPHAN"] = &domain.PaymentTransaction{
		ID: "TX-ORPHAN", OrderID: "ORD-CORRUPT", Amount: 10000, Status: domain.PaymentStatusSuccess, CreatedAt: time.Now(),
	}

	paySvc := service.NewPaymentService(oRepo, pRepo, payRepo, &mockTxManager{}, "secret-key-32-chars-minimum-len")

	// 1. Amount mismatch -> ErrInvalidAmount, stock untouched
	_, err := paySvc.ProcessWebhook(ctx, service.WebhookPayload{
		OrderID: "ORD-AMT", Amount: 15000, TransactionID: "TX-WRONG-AMT",
	})
	if !errors.Is(err, domain.ErrInvalidAmount) {
		t.Fatalf("expected ErrInvalidAmount, got %v", err)
	}
	if pRepo.products["8934588012112"].Stock != 10 {
		t.Errorf("expected stock untouched at 10, got %d", pRepo.products["8934588012112"].Stock)
	}

	// 2. Same order replay when order is NOT PAID -> must NOT issue exit QR!
	token, err := paySvc.ProcessWebhook(ctx, service.WebhookPayload{
		OrderID: "ORD-CORRUPT", Amount: 10000, TransactionID: "TX-ORPHAN",
	})
	if !errors.Is(err, domain.ErrInvalidOrderState) || token != "" {
		t.Fatalf("expected ErrInvalidOrderState and empty token, got err=%v token=%q", err, token)
	}

	// 3. Exact 64-char transaction_id succeeds, then second webhook with DIFFERENT tx_id on same PAID order returns same token without double decrement
	tx64 := strings.Repeat("A", domain.DefaultMaxTransactionIDLen)
	tok1, err := paySvc.ProcessWebhook(ctx, service.WebhookPayload{
		OrderID: "ORD-AMT", Amount: 20000, TransactionID: tx64,
	})
	if err != nil || tok1 == "" {
		t.Fatalf("expected 64-char tx_id payment to succeed, got err=%v", err)
	}
	tok2, err := paySvc.ProcessWebhook(ctx, service.WebhookPayload{
		OrderID: "ORD-AMT", Amount: 20000, TransactionID: "TX-SECOND-DIFF-ID",
	})
	if err != nil || tok2 != tok1 {
		t.Fatalf("expected same exit token on already-paid order, got err=%v tok2=%q tok1=%q", err, tok2, tok1)
	}
	if pRepo.products["8934588012112"].Stock != 8 {
		t.Errorf("expected stock decremented once to 8, got %d", pRepo.products["8934588012112"].Stock)
	}

	// 4. Unknown order -> ErrOrderNotFound; VerifySignature empty sig -> false
	if _, err := paySvc.ProcessWebhook(ctx, service.WebhookPayload{OrderID: "ORD-NOPE", Amount: 10000, TransactionID: "TX-NOPE"}); !errors.Is(err, domain.ErrOrderNotFound) {
		t.Errorf("expected ErrOrderNotFound, got %v", err)
	}
	if paySvc.VerifySignature([]byte(`{}`), "") {
		t.Errorf("expected empty signature to fail")
	}

	// 5. Custom provider option + concurrent webhooks with distinct transaction_ids on same PENDING order
	oRepo.orders["ORD-CONC"] = &domain.Order{
		ID: "ORD-CONC", CartID: "CRT-CONC", TotalAmount: 10000, Status: domain.StatusPending,
		CreatedAt: time.Now(), ExpiresAt: time.Now().Add(5 * time.Minute),
	}
	oRepo.items["ORD-CONC"] = []domain.OrderItem{{OrderID: "ORD-CONC", Barcode: "8934588012112", ProductName: "Trà Xanh", UnitPrice: 10000, Quantity: 2, Subtotal: 20000}}

	customPaySvc := service.NewPaymentService(oRepo, pRepo, payRepo, &mockTxManager{}, "secret", service.WithPaymentProvider("CUSTOM-BANK"))
	start := make(chan struct{})
	tokens := make(chan string, 5)
	var wg sync.WaitGroup
	for i := 0; i < 5; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			<-start
			tok, e := customPaySvc.ProcessWebhook(ctx, service.WebhookPayload{
				OrderID:       "ORD-CONC",
				Amount:        10000,
				TransactionID: fmt.Sprintf("TX-CONC-%d", idx),
			})
			if e != nil {
				t.Errorf("unexpected error in concurrent webhook %d: %v", idx, e)
			}
			tokens <- tok
		}(i)
	}
	close(start)
	wg.Wait()
	close(tokens)

	var firstTok string
	for tok := range tokens {
		if tok == "" {
			t.Errorf("expected non-empty token")
		}
		if firstTok == "" {
			firstTok = tok
		} else if tok != firstTok {
			t.Errorf("expected identical exit token across concurrent webhooks, got %q vs %q", tok, firstTok)
		}
	}
	if pRepo.products["8934588012112"].Stock != 6 {
		t.Errorf("expected stock decremented once from 8 to 6, got %d", pRepo.products["8934588012112"].Stock)
	}
	if len(payRepo.txs) == 0 {
		t.Errorf("expected transaction recorded")
	}
	// Verify custom provider was recorded on the winning transaction
	var foundCustom bool
	for id, tx := range payRepo.txs {
		if strings.HasPrefix(id, "TX-CONC-") && tx.Provider == "CUSTOM-BANK" {
			foundCustom = true
		}
	}
	if !foundCustom {
		t.Errorf("expected CUSTOM-BANK provider on recorded transaction")
	}

	// 6. Uppercase hex X-Signature rejected; same-order replay with wrong amount rejected; 0-VND order succeeds; expired order commits EXPIRED
	sig := "deadbeef"
	if paySvc.VerifySignature([]byte("body"), strings.ToUpper(sig)) {
		t.Errorf("expected uppercase hex signature to fail")
	}
	if _, err := paySvc.ProcessWebhook(ctx, service.WebhookPayload{
		OrderID: "ORD-AMT", Amount: 9999, TransactionID: tx64,
	}); !errors.Is(err, domain.ErrInvalidAmount) {
		t.Errorf("expected ErrInvalidAmount on existingTx replay with mismatched amount, got %v", err)
	}

	oRepo.orders["ORD-ZERO"] = &domain.Order{
		ID: "ORD-ZERO", CartID: "CRT-ZERO", TotalAmount: 0, Status: domain.StatusPending,
		CreatedAt: time.Now(), ExpiresAt: time.Now().Add(5 * time.Minute),
	}
	oRepo.items["ORD-ZERO"] = []domain.OrderItem{{OrderID: "ORD-ZERO", Barcode: "8934588012112", ProductName: "Free Promo", UnitPrice: 0, Quantity: 1, Subtotal: 0}}
	zeroTok, err := paySvc.ProcessWebhook(ctx, service.WebhookPayload{OrderID: "ORD-ZERO", Amount: 0, TransactionID: "TX-ZERO-VND"})
	if err != nil || zeroTok == "" || oRepo.orders["ORD-ZERO"].Status != domain.StatusPaid {
		t.Errorf("expected 0-VND order webhook to succeed, got err=%v tok=%q status=%s", err, zeroTok, oRepo.orders["ORD-ZERO"].Status)
	}

	oRepo.orders["ORD-EXP-COMMIT"] = &domain.Order{
		ID: "ORD-EXP-COMMIT", CartID: "CRT-EXPC", TotalAmount: 10000, Status: domain.StatusPending,
		CreatedAt: time.Now().Add(-10 * time.Minute), ExpiresAt: time.Now().Add(-1 * time.Minute),
	}
	if _, err := paySvc.ProcessWebhook(ctx, service.WebhookPayload{
		OrderID: "ORD-EXP-COMMIT", Amount: 10000, TransactionID: "TX-EXP-C",
	}); !errors.Is(err, domain.ErrOrderExpired) {
		t.Errorf("expected ErrOrderExpired, got %v", err)
	}
	if oRepo.orders["ORD-EXP-COMMIT"].Status != domain.StatusExpired {
		t.Errorf("expected ORD-EXP-COMMIT status persisted as EXPIRED, got %s", oRepo.orders["ORD-EXP-COMMIT"].Status)
	}
}
