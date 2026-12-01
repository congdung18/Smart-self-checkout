package service_test

import (
	"context"
	"testing"
	"time"

	"smart-self-checkout/internal/domain"
	"smart-self-checkout/internal/service"
)

// Mock OrderRepository
type mockOrderRepo struct {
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
	m.orders[order.ID] = order
	m.items[order.ID] = items
	return nil
}

func (m *mockOrderRepo) GetByID(ctx context.Context, orderID string) (*domain.Order, error) {
	if o, ok := m.orders[orderID]; ok {
		return o, nil
	}
	return nil, domain.ErrOrderNotFound
}

func (m *mockOrderRepo) GetWithItems(ctx context.Context, orderID string) (*domain.Order, []domain.OrderItem, error) {
	o, err := m.GetByID(ctx, orderID)
	if err != nil {
		return nil, nil, err
	}
	return o, m.items[orderID], nil
}

func (m *mockOrderRepo) GetWithItemsForUpdate(ctx context.Context, orderID string) (*domain.Order, []domain.OrderItem, error) {
	return m.GetWithItems(ctx, orderID)
}

func (m *mockOrderRepo) UpdateStatus(ctx context.Context, orderID string, status domain.OrderStatus, paidAt *time.Time) error {
	if o, ok := m.orders[orderID]; ok {
		o.Status = status
		o.PaidAt = paidAt
		return nil
	}
	return domain.ErrOrderNotFound
}

func (m *mockOrderRepo) GetExpiredPendingOrders(ctx context.Context, now time.Time, limit int) ([]*domain.Order, error) {
	var list []*domain.Order
	for _, o := range m.orders {
		if o.Status == domain.StatusPending && now.After(o.ExpiresAt) {
			list = append(list, o)
		}
	}
	return list, nil
}

// Mock TxManager (No-op)
type mockTxManager struct{}

func (m *mockTxManager) ExecTx(ctx context.Context, fn func(ctx context.Context) error) error {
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
	res, err := orderSvc.Checkout(ctx, "CRT-test")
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

	res, err := orderSvc.Checkout(ctx, "CRT-test")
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

	checkoutRes, err := orderSvc.Checkout(ctx, "CRT-test")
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
	_, err := orderSvc.Checkout(ctx, "CRT-test")
	if err != nil {
		t.Fatalf("First Checkout failed: %v", err)
	}

	// Second checkout on same cart (already CHECKED_OUT) must fail with ErrCartCheckedOut
	_, err = orderSvc.Checkout(ctx, "CRT-test")
	if err != domain.ErrCartCheckedOut {
		t.Fatalf("expected ErrCartCheckedOut on checked out cart, got %v", err)
	}

	// Checkout on ABANDONED cart must fail with ErrCartAbandoned
	cRepo.carts["CRT-test"].Status = domain.CartStatusAbandoned
	_, err = orderSvc.Checkout(ctx, "CRT-test")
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
