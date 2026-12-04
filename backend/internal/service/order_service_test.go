package service_test

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"smart-self-checkout/internal/domain"
	"smart-self-checkout/internal/service"
)

// Mock OrderRepository
type mockOrderRepo struct {
	mu     sync.Mutex
	orders map[string]*domain.Order
	items  map[string][]domain.OrderItem
}

func newMockOrderRepo() *mockOrderRepo {
	return &mockOrderRepo{
		orders: make(map[string]*domain.Order),
		items:  make(map[string][]domain.OrderItem),
	}
}

func (m *mockOrderRepo) CreateOrder(ctx context.Context, order *domain.Order, items []domain.OrderItem) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, existing := range m.orders {
		if order.IdempotencyKey != "" && existing.IdempotencyKey == order.IdempotencyKey {
			return domain.ErrIdempotencyKeyConflict
		}
		if existing.CartID == order.CartID && (existing.Status == domain.StatusPending || existing.Status == domain.StatusPaid) {
			return domain.ErrCartCheckedOut
		}
	}
	m.orders[order.ID] = order
	m.items[order.ID] = items
	return nil
}

func (m *mockOrderRepo) GetByID(ctx context.Context, orderID string) (*domain.Order, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if o, ok := m.orders[orderID]; ok {
		return o, nil
	}
	return nil, domain.ErrOrderNotFound
}

func (m *mockOrderRepo) GetByIdempotencyKey(ctx context.Context, key string) (*domain.Order, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, o := range m.orders {
		if o.IdempotencyKey == key {
			copyOrder := *o
			return &copyOrder, nil
		}
	}
	return nil, domain.ErrOrderNotFound
}

func (m *mockOrderRepo) GetWithItems(ctx context.Context, orderID string) (*domain.Order, []domain.OrderItem, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if o, ok := m.orders[orderID]; ok {
		return o, m.items[orderID], nil
	}
	return nil, nil, domain.ErrOrderNotFound
}

func (m *mockOrderRepo) GetWithItemsForUpdate(ctx context.Context, orderID string) (*domain.Order, []domain.OrderItem, error) {
	return m.GetWithItems(ctx, orderID)
}

func (m *mockOrderRepo) UpdateStatus(ctx context.Context, orderID string, status domain.OrderStatus, paidAt *time.Time) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if o, ok := m.orders[orderID]; ok {
		o.Status = status
		o.PaidAt = paidAt
		return nil
	}
	return domain.ErrOrderNotFound
}

func (m *mockOrderRepo) MarkExpiredIfPending(ctx context.Context, orderID string) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	o, ok := m.orders[orderID]
	if !ok {
		return false, nil
	}
	if o.Status != domain.StatusPending {
		return false, nil
	}
	o.Status = domain.StatusExpired
	return true, nil
}

func (m *mockOrderRepo) GetExpiredPendingOrders(ctx context.Context, now time.Time, limit int) ([]*domain.Order, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var list []*domain.Order
	for _, o := range m.orders {
		if o.Status == domain.StatusPending && now.After(o.ExpiresAt) {
			list = append(list, o)
		}
	}
	return list, nil
}

// Mock TxManager (Serializes transactions to simulate PostgreSQL row locks)
type mockTxManager struct {
	mu sync.Mutex
}

func (m *mockTxManager) ExecTx(ctx context.Context, fn func(ctx context.Context) error) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	return fn(ctx)
}

// Mock VietQRAdapter
type mockVietQRAdapter struct{}

func (m *mockVietQRAdapter) Generate(orderID string, amount int) (*domain.VietQRInfo, error) {
	return &domain.VietQRInfo{
		QRURL:    "https://img.vietqr.io/test.png",
		DeepLink: "vietqr://pay?test",
	}, nil
}

func TestOrderService_Workflow(t *testing.T) {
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
	cRepo := newMockCartRepo()
	_, _ = cRepo.CreateCart(ctx, "STORE-01")
	_ = cRepo.AddItem(ctx, "CRT-test", "8934588012112", 2)

	oRepo := newMockOrderRepo()
	txMgr := &mockTxManager{}
	vietqr := &mockVietQRAdapter{}
	secret := "test-secret"

	orderSvc := service.NewOrderService(oRepo, cRepo, pRepo, vietqr, txMgr, secret)

	// 1. Checkout (Creates PENDING order with 5m TTL)
	res, err := orderSvc.Checkout(ctx, "CRT-test", "")
	if err != nil {
		t.Fatalf("Checkout failed: %v", err)
	}
	if res.Status != domain.StatusPending {
		t.Errorf("expected PENDING status, got %s", res.Status)
	}
	if res.TotalAmount != 20000 {
		t.Errorf("expected 20000 VND total, got %d", res.TotalAmount)
	}

	// 2. Poll Status (Pending)
	statusResp, err := orderSvc.GetStatus(ctx, res.OrderID)
	if err != nil {
		t.Fatalf("GetStatus failed: %v", err)
	}
	if statusResp.Status != domain.StatusPending {
		t.Errorf("expected PENDING, got %s", statusResp.Status)
	}
	if statusResp.Receipt != nil {
		t.Errorf("expected no receipt for PENDING order")
	}

	// 3. Lazy Expiration Test: When time passes expires_at, next poll marks EXPIRED
	orderInDB := oRepo.orders[res.OrderID]
	orderInDB.ExpiresAt = time.Now().Add(-1 * time.Minute) // Force expired

	statusResp, err = orderSvc.GetStatus(ctx, res.OrderID)
	if err != nil {
		t.Fatalf("GetStatus after expired failed: %v", err)
	}
	if statusResp.Status != domain.StatusExpired {
		t.Errorf("expected EXPIRED status via lazy check, got %s", statusResp.Status)
	}
}

func TestOrderService_Options(t *testing.T) {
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
	cRepo := newMockCartRepo()
	_, _ = cRepo.CreateCart(ctx, "STORE-01")
	_ = cRepo.AddItem(ctx, "CRT-test", "8934588012112", 1)

	oRepo := newMockOrderRepo()
	txMgr := &mockTxManager{}
	vietqr := &mockVietQRAdapter{}
	secret := "test-secret"

	customTTL := 15 * time.Minute
	orderSvc := service.NewOrderService(
		oRepo, cRepo, pRepo, vietqr, txMgr, secret,
		service.WithOrderTTL(customTTL),
		service.WithOrderIDPrefix("CUSTOM"),
	)

	res, err := orderSvc.Checkout(ctx, "CRT-test", "")
	if err != nil {
		t.Fatalf("Checkout failed: %v", err)
	}

	if len(res.OrderID) < 6 || res.OrderID[:6] != "CUSTOM" {
		t.Errorf("expected order ID prefix CUSTOM, got %s", res.OrderID)
	}

	expectedExpiryMin := time.Now().Add(14 * time.Minute)
	expectedExpiryMax := time.Now().Add(16 * time.Minute)
	if res.ExpiresAt.Before(expectedExpiryMin) || res.ExpiresAt.After(expectedExpiryMax) {
		t.Errorf("expected expires_at ~ 15m from now, got %v", res.ExpiresAt)
	}
}

func TestOrderService_SimulatePaymentWithAuditTrail(t *testing.T) {
	ctx := context.Background()
	pRepo := &mockProductRepo{
		products: map[string]*domain.Product{
			"8934588012112": {
				Barcode: "8934588012112",
				Name:    "Trà Xanh Không Độ",
				Price:   10000,
				Stock:   10,
			},
		},
	}
	cRepo := newMockCartRepo()
	_, _ = cRepo.CreateCart(ctx, "STORE-01")
	_ = cRepo.AddItem(ctx, "CRT-test", "8934588012112", 2)

	oRepo := newMockOrderRepo()
	payRepo := newMockPaymentRepo()
	txMgr := &mockTxManager{}
	vietqr := &mockVietQRAdapter{}
	secret := "test-secret"

	paySvc := service.NewPaymentService(oRepo, pRepo, payRepo, txMgr, secret)

	orderSvc := service.NewOrderService(
		oRepo, cRepo, pRepo, vietqr, txMgr, secret,
		service.WithPaymentRepo(payRepo),
		service.WithPaymentFulfiller(paySvc),
	)

	checkoutRes, err := orderSvc.Checkout(ctx, "CRT-test", "")
	if err != nil {
		t.Fatalf("Checkout failed: %v", err)
	}

	payResp, err := orderSvc.SimulatePayment(ctx, checkoutRes.OrderID)
	if err != nil {
		t.Fatalf("SimulatePayment failed: %v", err)
	}
	if payResp.Status != domain.StatusPaid {
		t.Errorf("expected status PAID, got %s", payResp.Status)
	}

	// Stock should be decremented from 10 to 8
	if pRepo.products["8934588012112"].Stock != 8 {
		t.Errorf("expected stock 8, got %d", pRepo.products["8934588012112"].Stock)
	}

	// Payment transaction must be recorded for audit trail
	simTxID := "SIM-" + checkoutRes.OrderID
	txRec, err := payRepo.GetByTransactionID(ctx, simTxID)
	if err != nil || txRec == nil || txRec.OrderID != checkoutRes.OrderID {
		t.Errorf("expected payment_transactions record for %s, got tx=%+v err=%v", simTxID, txRec, err)
	}
}

func newOrderTestEnv(withPayRepo bool) (*service.OrderService, *mockOrderRepo, *mockCartRepo, *mockProductRepo, *mockPaymentRepo) {
	pRepo := defaultTestProducts()
	cRepo := newMockCartRepo()
	oRepo := newMockOrderRepo()
	payRepo := newMockPaymentRepo()
	var opts []service.OrderServiceOption
	if withPayRepo {
		opts = append(opts, service.WithPaymentRepo(payRepo))
	}
	svc := service.NewOrderService(oRepo, cRepo, pRepo, &mockVietQRAdapter{}, &mockTxManager{}, "test-secret", opts...)
	return svc, oRepo, cRepo, pRepo, payRepo
}

func TestOrderService_Checkout_InvalidCartStatus(t *testing.T) {
	ctx := context.Background()
	orderSvc, _, cRepo, _, _ := newOrderTestEnv(true)
	_, _ = cRepo.CreateCart(ctx, "STORE-01")
	_ = cRepo.AddItem(ctx, "CRT-test", "8934588012112", 2)

	if _, err := orderSvc.Checkout(ctx, "CRT-test", ""); err != nil {
		t.Fatalf("First Checkout failed: %v", err)
	}
	if _, err := orderSvc.Checkout(ctx, "CRT-test", ""); err != domain.ErrCartCheckedOut {
		t.Fatalf("expected ErrCartCheckedOut on checked out cart, got %v", err)
	}
	cRepo.carts["CRT-test"].Status = domain.CartStatusAbandoned
	if _, err := orderSvc.Checkout(ctx, "CRT-test", ""); err != domain.ErrCartAbandoned {
		t.Fatalf("expected ErrCartAbandoned on abandoned cart, got %v", err)
	}
}

func TestOrderService_CancelOrderAndSimulateEdgeCases(t *testing.T) {
	ctx := context.Background()
	orderSvc, oRepo, _, _, _ := newOrderTestEnv(true)
	seedOrder(oRepo, "ORD-EXPIRED", "CRT-1", 10000, domain.StatusPending, -5*time.Minute)
	seedOrder(oRepo, "ORD-CANCELLED", "CRT-2", 10000, domain.StatusCancelled, 5*time.Minute)

	if err := orderSvc.CancelOrder(ctx, "ORD-EXPIRED"); err != domain.ErrOrderExpired {
		t.Fatalf("expected ErrOrderExpired when cancelling expired order, got %v", err)
	}
	if oRepo.orders["ORD-EXPIRED"].Status != domain.StatusExpired {
		t.Errorf("expected ORD-EXPIRED status updated to EXPIRED, got %s", oRepo.orders["ORD-EXPIRED"].Status)
	}
	if _, err := orderSvc.SimulatePayment(ctx, "ORD-CANCELLED"); !errors.Is(err, domain.ErrInvalidOrderState) {
		t.Fatalf("expected ErrInvalidOrderState when simulating cancelled order, got %v", err)
	}
}

func TestOrderService_Checkout_Idempotency(t *testing.T) {
	ctx := context.Background()
	orderSvc, oRepo, cRepo, _, _ := newOrderTestEnv(false)
	cart1, _ := cRepo.CreateCart(ctx, "STORE-01")
	_ = cRepo.AddItem(ctx, cart1.ID, "8934588012112", 2)
	cart2, _ := cRepo.CreateCart(ctx, "STORE-01")
	_ = cRepo.AddItem(ctx, cart2.ID, "8934588012112", 1)

	first, err := orderSvc.Checkout(ctx, cart1.ID, "idemp-key-001")
	if err != nil || first.IsReplay {
		t.Fatalf("initial checkout failed: err=%v res=%+v", err, first)
	}
	retry, err := orderSvc.Checkout(ctx, cart1.ID, "idemp-key-001")
	if err != nil || !retry.IsReplay || retry.OrderID != first.OrderID || retry.TotalAmount != first.TotalAmount || len(oRepo.orders) != 1 {
		t.Fatalf("idempotent retry mismatch: err=%v retry=%+v count=%d", err, retry, len(oRepo.orders))
	}
	if _, err := orderSvc.Checkout(ctx, cart2.ID, "idemp-key-001"); !errors.Is(err, domain.ErrIdempotencyKeyConflict) {
		t.Errorf("expected ErrIdempotencyKeyConflict, got %v", err)
	}
	if _, err := orderSvc.Checkout(ctx, cart1.ID, "idemp-key-002"); !errors.Is(err, domain.ErrCartCheckedOut) {
		t.Errorf("expected ErrCartCheckedOut, got %v", err)
	}
	if _, err := orderSvc.Checkout(ctx, cart2.ID, strings.Repeat("x", domain.DefaultMaxIdempotencyKeyLen+1)); !errors.Is(err, domain.ErrInvalidIdempotencyKey) {
		t.Errorf("expected ErrInvalidIdempotencyKey, got %v", err)
	}
}

func TestOrderService_Checkout_ConcurrentSameCart(t *testing.T) {
	ctx := context.Background()

	t.Run("distinct keys create only one order", func(t *testing.T) {
		pRepo := &mockProductRepo{}
		cRepo := newMockCartRepo()
		cart, _ := cRepo.CreateCart(ctx, "STORE-01")
		_ = cRepo.AddItem(ctx, cart.ID, "8934588012112", 2)

		oRepo := newMockOrderRepo()
		txMgr := &mockTxManager{}
		vietqr := &mockVietQRAdapter{}
		orderSvc := service.NewOrderService(oRepo, cRepo, pRepo, vietqr, txMgr, "test-secret")

		const workers = 10
		start := make(chan struct{})
		errs := make(chan error, workers)
		var wg sync.WaitGroup

		for i := 0; i < workers; i++ {
			wg.Add(1)
			go func(idx int) {
				defer wg.Done()
				<-start
				_, err := orderSvc.Checkout(ctx, cart.ID, fmt.Sprintf("key-%d", idx))
				errs <- err
			}(i)
		}

		close(start)
		wg.Wait()
		close(errs)

		var successCount, checkedOutErrCount int
		for err := range errs {
			switch {
			case err == nil:
				successCount++
			case errors.Is(err, domain.ErrCartCheckedOut):
				checkedOutErrCount++
			default:
				t.Fatalf("unexpected error: %v", err)
			}
		}

		if successCount != 1 {
			t.Errorf("expected exactly 1 successful checkout, got %d", successCount)
		}
		if checkedOutErrCount != workers-1 {
			t.Errorf("expected %d ErrCartCheckedOut, got %d", workers-1, checkedOutErrCount)
		}
		if len(oRepo.orders) != 1 {
			t.Errorf("expected exactly 1 order created, got %d", len(oRepo.orders))
		}
	})

	t.Run("same idempotency key converges to one order", func(t *testing.T) {
		pRepo := &mockProductRepo{}
		cRepo := newMockCartRepo()
		cart, _ := cRepo.CreateCart(ctx, "STORE-01")
		_ = cRepo.AddItem(ctx, cart.ID, "8934588012112", 2)

		oRepo := newMockOrderRepo()
		txMgr := &mockTxManager{}
		vietqr := &mockVietQRAdapter{}
		orderSvc := service.NewOrderService(oRepo, cRepo, pRepo, vietqr, txMgr, "test-secret")

		const workers = 10
		start := make(chan struct{})
		type outcome struct {
			res *domain.CheckoutResult
			err error
		}
		results := make(chan outcome, workers)
		var wg sync.WaitGroup

		for i := 0; i < workers; i++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				<-start
				res, err := orderSvc.Checkout(ctx, cart.ID, "same-race-key")
				results <- outcome{res: res, err: err}
			}()
		}

		close(start)
		wg.Wait()
		close(results)

		var orderID string
		for out := range results {
			if out.err != nil {
				t.Fatalf("expected all concurrent retries with same key to succeed, got %v", out.err)
			}
			if orderID == "" {
				orderID = out.res.OrderID
			} else if out.res.OrderID != orderID {
				t.Errorf("expected consistent order_id %s, got %s", orderID, out.res.OrderID)
			}
		}
		if len(oRepo.orders) != 1 {
			t.Errorf("expected exactly 1 order created, got %d", len(oRepo.orders))
		}
	})
}

func TestOrderService_Checkout_EmptyKeyMultipleCarts(t *testing.T) {
	ctx := context.Background()
	pRepo := &mockProductRepo{}
	cRepo := newMockCartRepo()
	cart1, _ := cRepo.CreateCart(ctx, "STORE-01")
	_ = cRepo.AddItem(ctx, cart1.ID, "8934588012112", 1)
	cart2, _ := cRepo.CreateCart(ctx, "STORE-01")
	_ = cRepo.AddItem(ctx, cart2.ID, "8934588012112", 2)

	oRepo := newMockOrderRepo()
	txMgr := &mockTxManager{}
	vietqr := &mockVietQRAdapter{}
	orderSvc := service.NewOrderService(oRepo, cRepo, pRepo, vietqr, txMgr, "test-secret")

	res1, err := orderSvc.Checkout(ctx, cart1.ID, "")
	if err != nil {
		t.Fatalf("cart1 checkout without key failed: %v", err)
	}
	res2, err := orderSvc.Checkout(ctx, cart2.ID, "")
	if err != nil {
		t.Fatalf("cart2 checkout without key failed: %v", err)
	}
	if res1.OrderID == res2.OrderID {
		t.Errorf("expected distinct order IDs for distinct carts")
	}
}

type commitTrackingTxManager struct {
	committed bool
	rolled    bool
}

func (m *commitTrackingTxManager) ExecTx(ctx context.Context, fn func(ctx context.Context) error) error {
	if err := fn(ctx); err != nil {
		m.rolled = true
		return err
	}
	m.committed = true
	return nil
}

func TestOrderService_CancelExpiredCommitsTransaction(t *testing.T) {
	ctx := context.Background()
	oRepo := newMockOrderRepo()
	seedOrder(oRepo, "ORD-EXP-TX", "CRT-EXP-TX", 10000, domain.StatusPending, -1*time.Minute)

	txMgr := &commitTrackingTxManager{}
	orderSvc := service.NewOrderService(oRepo, newMockCartRepo(), &mockProductRepo{}, &mockVietQRAdapter{}, txMgr, "test-secret")

	err := orderSvc.CancelOrder(ctx, "ORD-EXP-TX")
	if !errors.Is(err, domain.ErrOrderExpired) {
		t.Fatalf("expected ErrOrderExpired, got %v", err)
	}
	if !txMgr.committed || txMgr.rolled || oRepo.orders["ORD-EXP-TX"].Status != domain.StatusExpired {
		t.Errorf("expected committed EXPIRED status, got committed=%v rolled=%v status=%s", txMgr.committed, txMgr.rolled, oRepo.orders["ORD-EXP-TX"].Status)
	}
}

func TestOrderService_AdditionalEdgeCases(t *testing.T) {
	ctx := context.Background()
	orderSvc, _, cRepo, pRepo, _ := newOrderTestEnv(false)
	pRepo.products["8934588012112"].Stock = 10

	// 1. Checkout missing cart -> ErrCartNotFound; empty cart -> ErrCartEmpty
	if _, err := orderSvc.Checkout(ctx, "CRT-NOPE", ""); !errors.Is(err, domain.ErrCartNotFound) {
		t.Errorf("expected ErrCartNotFound, got %v", err)
	}
	emptyCart, _ := cRepo.CreateCart(ctx, "STORE-01")
	if _, err := orderSvc.Checkout(ctx, emptyCart.ID, ""); !errors.Is(err, domain.ErrCartEmpty) {
		t.Errorf("expected ErrCartEmpty, got %v", err)
	}

	// 2. Whitespace-only Idempotency-Key treated as empty across two carts; 128-char key passes
	c1, _ := cRepo.CreateCart(ctx, "STORE-01")
	_ = cRepo.AddItem(ctx, c1.ID, "8934588012112", 1)
	c2, _ := cRepo.CreateCart(ctx, "STORE-01")
	_ = cRepo.AddItem(ctx, c2.ID, "8934588012112", 1)

	r1, err := orderSvc.Checkout(ctx, c1.ID, "   ")
	if err != nil {
		t.Fatalf("expected whitespace key checkout on c1 to succeed, got %v", err)
	}
	r2, err := orderSvc.Checkout(ctx, c2.ID, "   ")
	if err != nil || r2.OrderID == r1.OrderID {
		t.Fatalf("expected separate order on c2 with whitespace key, got err=%v r2=%+v", err, r2)
	}

	c3, _ := cRepo.CreateCart(ctx, "STORE-01")
	_ = cRepo.AddItem(ctx, c3.ID, "8934588012112", 1)
	key128 := strings.Repeat("K", domain.DefaultMaxIdempotencyKeyLen)
	r3, err := orderSvc.Checkout(ctx, c3.ID, key128)
	if err != nil {
		t.Fatalf("expected 128-char key to succeed, got %v", err)
	}

	// 3. Fallback SimulatePayment (without paymentFulfiller): PAID + idempotent retry + EXPIRED + missing order
	payResp, err := orderSvc.SimulatePayment(ctx, r3.OrderID)
	if err != nil || payResp.Status != domain.StatusPaid || payResp.Receipt == nil {
		t.Fatalf("expected fallback SimulatePayment to succeed with receipt, got err=%v resp=%+v", err, payResp)
	}
	if pRepo.products["8934588012112"].Stock != 9 {
		t.Errorf("expected stock decremented to 9, got %d", pRepo.products["8934588012112"].Stock)
	}
	// Idempotent retry on already PAID order does not decrement stock again
	if _, err := orderSvc.SimulatePayment(ctx, r3.OrderID); err != nil {
		t.Fatalf("expected idempotent SimulatePayment on PAID order to succeed, got %v", err)
	}
	if pRepo.products["8934588012112"].Stock != 9 {
		t.Errorf("expected stock still 9, got %d", pRepo.products["8934588012112"].Stock)
	}

	// Replay Checkout with key128 after order is PAID -> returns PAID status
	replayPaid, err := orderSvc.Checkout(ctx, c3.ID, key128)
	if err != nil || !replayPaid.IsReplay || replayPaid.OrderID != r3.OrderID || replayPaid.Status != domain.StatusPaid {
		t.Errorf("expected PAID replay result, got err=%v res=%+v", err, replayPaid)
	}

	// 4. CancelOrder edge cases: PAID -> ErrInvalidOrderState; missing -> ErrOrderNotFound; valid PENDING -> CANCELLED then retry CancelOrder -> ErrInvalidOrderState
	if err := orderSvc.CancelOrder(ctx, r3.OrderID); !errors.Is(err, domain.ErrInvalidOrderState) {
		t.Errorf("expected ErrInvalidOrderState cancelling PAID order, got %v", err)
	}
	if err := orderSvc.CancelOrder(ctx, "ORD-MISSING"); !errors.Is(err, domain.ErrOrderNotFound) {
		t.Errorf("expected ErrOrderNotFound, got %v", err)
	}
	if err := orderSvc.CancelOrder(ctx, r1.OrderID); err != nil {
		t.Fatalf("expected CancelOrder on PENDING order to succeed, got %v", err)
	}
	if err := orderSvc.CancelOrder(ctx, r1.OrderID); !errors.Is(err, domain.ErrInvalidOrderState) {
		t.Errorf("expected ErrInvalidOrderState on repeat cancel, got %v", err)
	}

	// 5. GetStatus on missing order -> ErrOrderNotFound; on PAID order -> includes ExitQR
	if _, err := orderSvc.GetStatus(ctx, "ORD-MISSING"); !errors.Is(err, domain.ErrOrderNotFound) {
		t.Errorf("expected ErrOrderNotFound on GetStatus, got %v", err)
	}
	st, err := orderSvc.GetStatus(ctx, r3.OrderID)
	if err != nil || st.Status != domain.StatusPaid || st.Receipt == nil || st.Receipt.ExitQRPayload == "" {
		t.Errorf("expected PAID status with receipt, got err=%v st=%+v", err, st)
	}

	// 6. Fallback SimulatePayment retry returns IDENTICAL ExitQR (using PaidAt, not new time.Now)
	time.Sleep(1100 * time.Millisecond) // crosses 1s RFC3339 boundary to catch time.Now() vs PaidAt bug
	payResp2, err := orderSvc.SimulatePayment(ctx, r3.OrderID)
	if err != nil || payResp2.Receipt == nil || payResp2.Receipt.ExitQRPayload != payResp.Receipt.ExitQRPayload {
		t.Errorf("expected identical ExitQR on SimulatePayment retry: first=%q second=%v err=%v", payResp.Receipt.ExitQRPayload, payResp2.Receipt, err)
	}

	// 7. 100 multi-byte UTF-8 runes (200 bytes <= 128 chars) Idempotency-Key succeeds
	c4, _ := cRepo.CreateCart(ctx, "STORE-01")
	_ = cRepo.AddItem(ctx, c4.ID, "8934588012112", 1)
	uniKey100 := strings.Repeat("Ă", 100)
	if _, err := orderSvc.Checkout(ctx, c4.ID, uniKey100); err != nil {
		t.Errorf("expected 100-rune UTF-8 Idempotency-Key to succeed, got %v", err)
	}

	// 8. Checkout blocks deactivated item and WithOrderIDPrefix trims whitespace
	c5, _ := cRepo.CreateCart(ctx, "STORE-01")
	_ = cRepo.AddItem(ctx, c5.ID, "8934588012112", 1)
	cRepo.mu.Lock()
	cRepo.inactive["8934588012112"] = true
	cRepo.mu.Unlock()
	if _, err := orderSvc.Checkout(ctx, c5.ID, ""); !errors.Is(err, domain.ErrProductInactive) {
		t.Errorf("expected ErrProductInactive on Checkout for deactivated item, got %v", err)
	}

	cRepo.mu.Lock()
	cRepo.inactive["8934588012112"] = false
	cRepo.mu.Unlock()
	spacePrefixSvc := service.NewOrderService(newMockOrderRepo(), cRepo, pRepo, &mockVietQRAdapter{}, &mockTxManager{}, "test-secret", service.WithOrderIDPrefix("   "))
	resSpace, err := spacePrefixSvc.Checkout(ctx, c5.ID, "")
	if err != nil || !strings.HasPrefix(resSpace.OrderID, domain.DefaultOrderIDPrefix+"-") {
		t.Errorf("expected default prefix %s when whitespace prefix provided, got err=%v id=%v", domain.DefaultOrderIDPrefix, err, resSpace)
	}
}
