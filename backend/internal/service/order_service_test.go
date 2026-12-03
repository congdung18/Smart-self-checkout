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
	exists, err := payRepo.ExistsByTransactionID(ctx, simTxID)
	if err != nil || !exists {
		t.Errorf("expected payment_transactions record for %s", simTxID)
	}
}

func TestOrderService_Checkout_InvalidCartStatus(t *testing.T) {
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

	orderSvc := service.NewOrderService(
		oRepo, cRepo, pRepo, vietqr, txMgr, "test-secret",
		service.WithPaymentRepo(payRepo),
	)

	// First checkout should succeed
	_, err := orderSvc.Checkout(ctx, "CRT-test", "")
	if err != nil {
		t.Fatalf("First Checkout failed: %v", err)
	}

	// Second checkout on same cart (already CHECKED_OUT) must fail with ErrCartCheckedOut
	_, err = orderSvc.Checkout(ctx, "CRT-test", "")
	if err != domain.ErrCartCheckedOut {
		t.Fatalf("expected ErrCartCheckedOut on checked out cart, got %v", err)
	}

	// Checkout on ABANDONED cart must fail with ErrCartAbandoned
	cRepo.carts["CRT-test"].Status = domain.CartStatusAbandoned
	_, err = orderSvc.Checkout(ctx, "CRT-test", "")
	if err != domain.ErrCartAbandoned {
		t.Fatalf("expected ErrCartAbandoned on abandoned cart, got %v", err)
	}
}

func TestOrderService_CancelOrderAndSimulateEdgeCases(t *testing.T) {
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
	oRepo := newMockOrderRepo()
	payRepo := newMockPaymentRepo()
	txMgr := &mockTxManager{}
	vietqr := &mockVietQRAdapter{}

	orderSvc := service.NewOrderService(
		oRepo, cRepo, pRepo, vietqr, txMgr, "test-secret",
		service.WithPaymentRepo(payRepo),
	)

	// 1. Order expired before cancellation
	oRepo.orders["ORD-EXPIRED"] = &domain.Order{
		ID:          "ORD-EXPIRED",
		CartID:      "CRT-1",
		TotalAmount: 10000,
		Status:      domain.StatusPending,
		CreatedAt:   time.Now().Add(-10 * time.Minute),
		ExpiresAt:   time.Now().Add(-5 * time.Minute),
	}
	err := orderSvc.CancelOrder(ctx, "ORD-EXPIRED")
	if err != domain.ErrOrderExpired {
		t.Fatalf("expected ErrOrderExpired when cancelling expired order, got %v", err)
	}

	// 2. SimulatePayment on CANCELLED order must fail
	oRepo.orders["ORD-CANCELLED"] = &domain.Order{
		ID:          "ORD-CANCELLED",
		CartID:      "CRT-2",
		TotalAmount: 10000,
		Status:      domain.StatusCancelled,
		CreatedAt:   time.Now(),
		ExpiresAt:   time.Now().Add(5 * time.Minute),
	}
	_, err = orderSvc.SimulatePayment(ctx, "ORD-CANCELLED")
	if err == nil {
		t.Fatalf("expected error when simulating payment for cancelled order, got nil")
	}
}

func TestOrderService_Checkout_Idempotency(t *testing.T) {
	ctx := context.Background()
	pRepo := &mockProductRepo{
		products: map[string]*domain.Product{
			"8934588012112": {
				Barcode: "8934588012112",
				Name:    "Trà Xanh Không Độ",
				Price:   10000,
				Stock:   50,
			},
		},
	}
	cRepo := newMockCartRepo()
	cart1, _ := cRepo.CreateCart(ctx, "STORE-01")
	_ = cRepo.AddItem(ctx, cart1.ID, "8934588012112", 2)

	cart2, _ := cRepo.CreateCart(ctx, "STORE-01")
	_ = cRepo.AddItem(ctx, cart2.ID, "8934588012112", 1)

	oRepo := newMockOrderRepo()
	txMgr := &mockTxManager{}
	vietqr := &mockVietQRAdapter{}
	orderSvc := service.NewOrderService(oRepo, cRepo, pRepo, vietqr, txMgr, "test-secret")

	// 1. Initial checkout with Idempotency-Key
	first, err := orderSvc.Checkout(ctx, cart1.ID, "idemp-key-001")
	if err != nil {
		t.Fatalf("initial checkout failed: %v", err)
	}
	if first.IsReplay {
		t.Errorf("expected IsReplay=false on first checkout")
	}

	// 2. Retry with same Idempotency-Key and same cart_id -> returns original order
	retry, err := orderSvc.Checkout(ctx, cart1.ID, "idemp-key-001")
	if err != nil {
		t.Fatalf("idempotent retry failed: %v", err)
	}
	if !retry.IsReplay {
		t.Errorf("expected IsReplay=true on retry")
	}
	if retry.OrderID != first.OrderID || retry.TotalAmount != first.TotalAmount {
		t.Errorf("expected same order (%s, %d), got (%s, %d)", first.OrderID, first.TotalAmount, retry.OrderID, retry.TotalAmount)
	}
	if len(oRepo.orders) != 1 {
		t.Errorf("expected 1 order in repo, got %d", len(oRepo.orders))
	}

	// 3. Reusing same Idempotency-Key for a different cart_id -> ErrIdempotencyKeyConflict
	_, err = orderSvc.Checkout(ctx, cart2.ID, "idemp-key-001")
	if !errors.Is(err, domain.ErrIdempotencyKeyConflict) {
		t.Errorf("expected ErrIdempotencyKeyConflict, got %v", err)
	}

	// 4. Different Idempotency-Key on already CHECKED_OUT cart1 -> ErrCartCheckedOut
	_, err = orderSvc.Checkout(ctx, cart1.ID, "idemp-key-002")
	if !errors.Is(err, domain.ErrCartCheckedOut) {
		t.Errorf("expected ErrCartCheckedOut, got %v", err)
	}

	// 5. Oversized Idempotency-Key -> ErrInvalidIdempotencyKey
	_, err = orderSvc.Checkout(ctx, cart2.ID, strings.Repeat("x", domain.DefaultMaxIdempotencyKeyLen+1))
	if !errors.Is(err, domain.ErrInvalidIdempotencyKey) {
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
