package http_test

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"smart-self-checkout/internal/domain"
	handler "smart-self-checkout/internal/handler/http"
	"smart-self-checkout/internal/service"
)

// In-memory repositories for handler testing
type mockProductRepo struct {
	products map[string]*domain.Product
}

func (m *mockProductRepo) GetByBarcode(ctx context.Context, barcode string) (*domain.Product, error) {
	if p, ok := m.products[barcode]; ok {
		return p, nil
	}
	return nil, domain.ErrProductNotFound
}

func (m *mockProductRepo) DecrementStock(ctx context.Context, barcode string, quantity int) error {
	if p, ok := m.products[barcode]; ok {
		p.Stock -= quantity
		return nil
	}
	return domain.ErrProductNotFound
}

type mockCartRepo struct {
	mu          sync.Mutex
	carts       map[string]*domain.Cart
	items       map[string]map[string]int
	cartCounter int
}

func (m *mockCartRepo) CreateCart(ctx context.Context, storeID string) (*domain.Cart, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.cartCounter++
	c := &domain.Cart{
		ID:        fmt.Sprintf("CRT-%d", 100+m.cartCounter),
		StoreID:   storeID,
		Status:    domain.CartStatusActive,
		CreatedAt: time.Now(),
	}
	m.carts[c.ID] = c
	m.items[c.ID] = make(map[string]int)
	return c, nil
}

func (m *mockCartRepo) GetCart(ctx context.Context, cartID string) (*domain.Cart, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if c, ok := m.carts[cartID]; ok {
		copyCart := *c
		return &copyCart, nil
	}
	return nil, domain.ErrCartNotFound
}

func (m *mockCartRepo) GetCartSummary(ctx context.Context, cartID string) (*domain.CartSummary, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	c, ok := m.carts[cartID]
	if !ok {
		return nil, domain.ErrCartNotFound
	}
	var items []domain.CartItem
	var total int
	for barcode, qty := range m.items[cartID] {
		p := 10000
		subtotal := p * qty
		total += subtotal
		items = append(items, domain.CartItem{
			CartID:    cartID,
			Barcode:   barcode,
			Name:      "Product",
			UnitPrice: p,
			Quantity:  qty,
			Subtotal:  subtotal,
		})
	}
	return &domain.CartSummary{
		CartID:      c.ID,
		StoreID:     c.StoreID,
		Status:      c.Status,
		Items:       items,
		TotalAmount: total,
	}, nil
}

func (m *mockCartRepo) GetCartSummaryForUpdate(ctx context.Context, cartID string) (*domain.CartSummary, error) {
	return m.GetCartSummary(ctx, cartID)
}

func (m *mockCartRepo) AddItem(ctx context.Context, cartID, barcode string, quantity int) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.items[cartID][barcode] += quantity
	return nil
}

func (m *mockCartRepo) UpdateItemQuantity(ctx context.Context, cartID, barcode string, quantity int) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if quantity <= 0 {
		delete(m.items[cartID], barcode)
		return nil
	}
	m.items[cartID][barcode] = quantity
	return nil
}

func (m *mockCartRepo) RemoveItem(ctx context.Context, cartID, barcode string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.items[cartID], barcode)
	return nil
}

func (m *mockCartRepo) UpdateCartStatus(ctx context.Context, cartID string, status domain.CartStatus) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if c, ok := m.carts[cartID]; ok {
		c.Status = status
		return nil
	}
	return domain.ErrCartNotFound
}

func (m *mockCartRepo) MarkCartCheckedOut(ctx context.Context, cartID string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	c, ok := m.carts[cartID]
	if !ok {
		return domain.ErrCartNotFound
	}
	if c.Status != domain.CartStatusActive {
		return domain.ErrCartCheckedOut
	}
	c.Status = domain.CartStatusCheckedOut
	return nil
}

type mockOrderRepo struct {
	mu     sync.Mutex
	orders map[string]*domain.Order
	items  map[string][]domain.OrderItem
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
	return nil, nil
}

type mockPaymentRepo struct {
	txs map[string]*domain.PaymentTransaction
}

func (m *mockPaymentRepo) ExistsByTransactionID(ctx context.Context, transactionID string) (bool, error) {
	_, ok := m.txs[transactionID]
	return ok, nil
}

func (m *mockPaymentRepo) CreateTransaction(ctx context.Context, tx *domain.PaymentTransaction) error {
	m.txs[tx.ID] = tx
	return nil
}

type mockTxManager struct {
	mu sync.Mutex
}

func (m *mockTxManager) ExecTx(ctx context.Context, fn func(ctx context.Context) error) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	return fn(ctx)
}

type mockVietQRAdapter struct{}

func (m *mockVietQRAdapter) Generate(orderID string, amount int) (*domain.VietQRInfo, error) {
	return &domain.VietQRInfo{
		QRURL:    "https://img.vietqr.io/test.png",
		DeepLink: "vietqr://pay?test",
	}, nil
}

func setupTestServer() (http.Handler, string) {
	secret := "test-secret-32-chars-long-secure"
	pRepo := &mockProductRepo{
		products: map[string]*domain.Product{
			"8934588012112": {
				Barcode:  "8934588012112",
				Name:     "Trà Xanh",
				Price:    10000,
				Stock:    100,
				IsActive: true,
			},
		},
	}
	cRepo := &mockCartRepo{
		carts: make(map[string]*domain.Cart),
		items: make(map[string]map[string]int),
	}
	oRepo := &mockOrderRepo{
		orders: make(map[string]*domain.Order),
		items:  make(map[string][]domain.OrderItem),
	}
	payRepo := &mockPaymentRepo{
		txs: make(map[string]*domain.PaymentTransaction),
	}
	txMgr := &mockTxManager{}
	vietqr := &mockVietQRAdapter{}

	cartSvc := service.NewCartService(cRepo, pRepo)
	orderSvc := service.NewOrderService(oRepo, cRepo, pRepo, vietqr, txMgr, secret)
	paySvc := service.NewPaymentService(oRepo, pRepo, payRepo, txMgr, secret)

	cartH := handler.NewCartHandler(cartSvc)
	orderH := handler.NewOrderHandler(orderSvc)
	webhookH := handler.NewWebhookHandler(paySvc)

	return handler.NewRouter(cartH, orderH, webhookH), secret
}

func TestHTTP_EndToEndFlow(t *testing.T) {
	router, secret := setupTestServer()

	// 1. POST /api/v1/carts
	reqBody := bytes.NewBufferString(`{"store_id":"STORE-01"}`)
	req := httptest.NewRequest(http.MethodPost, "/api/v1/carts", reqBody)
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)

	if rec.Code != http.StatusCreated {
		t.Fatalf("expected 201 Created, got %d", rec.Code)
	}

	var cartResp map[string]any
	_ = json.NewDecoder(rec.Body).Decode(&cartResp)
	cartID := cartResp["cart_id"].(string)

	// 2. POST /api/v1/carts/{id}/items
	addItemBody := bytes.NewBufferString(`{"barcode":"8934588012112","quantity":2}`)
	req = httptest.NewRequest(http.MethodPost, "/api/v1/carts/"+cartID+"/items", addItemBody)
	rec = httptest.NewRecorder()
	router.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 OK, got %d", rec.Code)
	}

	// 3. POST /api/v1/orders/checkout
	checkoutBody := bytes.NewBufferString(`{"cart_id":"` + cartID + `"}`)
	req = httptest.NewRequest(http.MethodPost, "/api/v1/orders/checkout", checkoutBody)
	rec = httptest.NewRecorder()
	router.ServeHTTP(rec, req)

	if rec.Code != http.StatusCreated {
		t.Fatalf("expected 201 Created on checkout, got %d (body: %s)", rec.Code, rec.Body.String())
	}

	var orderResp map[string]any
	_ = json.NewDecoder(rec.Body).Decode(&orderResp)
	orderID := orderResp["order_id"].(string)

	// 4. GET /api/v1/orders/{id}/status (PENDING)
	req = httptest.NewRequest(http.MethodGet, "/api/v1/orders/"+orderID+"/status", nil)
	rec = httptest.NewRecorder()
	router.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 OK on status, got %d", rec.Code)
	}

	// 5. POST /api/v1/webhooks/payment with HMAC
	webhookPayload := `{"order_id":"` + orderID + `","amount":20000,"transaction_id":"TX-1001"}`
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(webhookPayload))
	sig := hex.EncodeToString(mac.Sum(nil))

	req = httptest.NewRequest(http.MethodPost, "/api/v1/webhooks/payment", bytes.NewBufferString(webhookPayload))
	req.Header.Set("X-Signature", sig)
	rec = httptest.NewRecorder()
	router.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 OK on webhook, got %d (body: %s)", rec.Code, rec.Body.String())
	}

	// 6. GET /api/v1/orders/{id}/status (PAID with exit receipt)
	req = httptest.NewRequest(http.MethodGet, "/api/v1/orders/"+orderID+"/status", nil)
	rec = httptest.NewRecorder()
	router.ServeHTTP(rec, req)

	var paidStatusResp map[string]any
	_ = json.NewDecoder(rec.Body).Decode(&paidStatusResp)
	if paidStatusResp["status"] != "PAID" {
		t.Errorf("expected status PAID, got %v", paidStatusResp["status"])
	}
	if paidStatusResp["receipt"] == nil {
		t.Errorf("expected receipt with exit_qr_payload")
	}
}

func TestHTTP_PayloadTooLarge(t *testing.T) {
	pRepo := &mockProductRepo{products: make(map[string]*domain.Product)}
	cRepo := &mockCartRepo{carts: make(map[string]*domain.Cart), items: make(map[string]map[string]int)}
	oRepo := &mockOrderRepo{orders: make(map[string]*domain.Order), items: make(map[string][]domain.OrderItem)}
	payRepo := &mockPaymentRepo{txs: make(map[string]*domain.PaymentTransaction)}
	txMgr := &mockTxManager{}
	vietqrAdapter := &mockVietQRAdapter{}
	secret := "test-secret"

	cartSvc := service.NewCartService(cRepo, pRepo)
	orderSvc := service.NewOrderService(oRepo, cRepo, pRepo, vietqrAdapter, txMgr, secret)
	paySvc := service.NewPaymentService(oRepo, pRepo, payRepo, txMgr, secret)

	cartHandler := handler.NewCartHandler(cartSvc)
	orderHandler := handler.NewOrderHandler(orderSvc)
	webhookHandler := handler.NewWebhookHandler(paySvc)
	router := handler.NewRouter(cartHandler, orderHandler, webhookHandler)

	// Webhook with oversized payload > 64KB
	oversized := bytes.Repeat([]byte("a"), 70*1024)
	req := httptest.NewRequest(http.MethodPost, "/api/v1/webhooks/payment", bytes.NewReader(oversized))
	req.Header.Set("X-Signature", "some-sig")
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)

	if rec.Code != http.StatusRequestEntityTooLarge {
		t.Errorf("expected 413 RequestEntityTooLarge on oversized webhook payload, got %d", rec.Code)
	}
}

func TestHTTP_InvalidOrderStateConflict(t *testing.T) {
	router, secret := setupTestServer()

	// Create cart, add item, checkout, then cancel
	req := httptest.NewRequest(http.MethodPost, "/api/v1/carts", bytes.NewBufferString(`{"store_id":"STORE-01"}`))
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	var cartResp map[string]any
	_ = json.NewDecoder(rec.Body).Decode(&cartResp)
	cartID := cartResp["cart_id"].(string)

	req = httptest.NewRequest(http.MethodPost, "/api/v1/carts/"+cartID+"/items", bytes.NewBufferString(`{"barcode":"8934588012112","quantity":1}`))
	rec = httptest.NewRecorder()
	router.ServeHTTP(rec, req)

	req = httptest.NewRequest(http.MethodPost, "/api/v1/orders/checkout", bytes.NewBufferString(`{"cart_id":"`+cartID+`"}`))
	rec = httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	var orderResp map[string]any
	_ = json.NewDecoder(rec.Body).Decode(&orderResp)
	orderID := orderResp["order_id"].(string)

	// Cancel order
	req = httptest.NewRequest(http.MethodPost, "/api/v1/orders/"+orderID+"/cancel", nil)
	rec = httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 OK on cancel, got %d", rec.Code)
	}

	// Webhook on CANCELLED order must return 409 Conflict (not 500)
	webhookPayload := `{"order_id":"` + orderID + `","amount":10000,"transaction_id":"TX-CANCEL-99"}`
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(webhookPayload))
	sig := hex.EncodeToString(mac.Sum(nil))

	req = httptest.NewRequest(http.MethodPost, "/api/v1/webhooks/payment", bytes.NewBufferString(webhookPayload))
	req.Header.Set("X-Signature", sig)
	rec = httptest.NewRecorder()
	router.ServeHTTP(rec, req)

	if rec.Code != http.StatusConflict {
		t.Errorf("expected 409 Conflict for webhook on cancelled order, got %d (body: %s)", rec.Code, rec.Body.String())
	}
}

func createCartWithItemForTest(t *testing.T, router http.Handler) string {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, "/api/v1/carts", bytes.NewBufferString(`{"store_id":"STORE-01"}`))
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	if rec.Code != http.StatusCreated {
		t.Fatalf("expected 201 on create cart, got %d", rec.Code)
	}
	var cartResp map[string]any
	_ = json.NewDecoder(rec.Body).Decode(&cartResp)
	cartID := cartResp["cart_id"].(string)

	req = httptest.NewRequest(http.MethodPost, "/api/v1/carts/"+cartID+"/items", bytes.NewBufferString(`{"barcode":"8934588012112","quantity":2}`))
	rec = httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 on add item, got %d", rec.Code)
	}
	return cartID
}

func TestHTTP_CheckoutIdempotency(t *testing.T) {
	router, _ := setupTestServer()
	cart1 := createCartWithItemForTest(t, router)
	cart2 := createCartWithItemForTest(t, router)

	// 1. First checkout -> 201 Created
	req := httptest.NewRequest(http.MethodPost, "/api/v1/orders/checkout", bytes.NewBufferString(`{"cart_id":"`+cart1+`"}`))
	req.Header.Set("Idempotency-Key", "idemp-http-001")
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	if rec.Code != http.StatusCreated {
		t.Fatalf("expected 201 Created, got %d (body: %s)", rec.Code, rec.Body.String())
	}
	var firstResp map[string]any
	_ = json.NewDecoder(rec.Body).Decode(&firstResp)

	// 2. Retry with same Idempotency-Key and cart_id -> 200 OK with same order_id
	req = httptest.NewRequest(http.MethodPost, "/api/v1/orders/checkout", bytes.NewBufferString(`{"cart_id":"`+cart1+`"}`))
	req.Header.Set("Idempotency-Key", "idemp-http-001")
	rec = httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 OK on idempotent retry, got %d (body: %s)", rec.Code, rec.Body.String())
	}
	var retryResp map[string]any
	_ = json.NewDecoder(rec.Body).Decode(&retryResp)
	if retryResp["order_id"] != firstResp["order_id"] {
		t.Errorf("expected same order_id %v, got %v", firstResp["order_id"], retryResp["order_id"])
	}

	// 3. Same Idempotency-Key with different cart_id -> 409 Conflict
	req = httptest.NewRequest(http.MethodPost, "/api/v1/orders/checkout", bytes.NewBufferString(`{"cart_id":"`+cart2+`"}`))
	req.Header.Set("Idempotency-Key", "idemp-http-001")
	rec = httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	if rec.Code != http.StatusConflict {
		t.Errorf("expected 409 Conflict for key reused with different cart, got %d (body: %s)", rec.Code, rec.Body.String())
	}

	// 4. Different Idempotency-Key on checked out cart1 -> 400 Bad Request
	req = httptest.NewRequest(http.MethodPost, "/api/v1/orders/checkout", bytes.NewBufferString(`{"cart_id":"`+cart1+`"}`))
	req.Header.Set("Idempotency-Key", "idemp-http-002")
	rec = httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Errorf("expected 400 Bad Request on checked out cart with new key, got %d (body: %s)", rec.Code, rec.Body.String())
	}
}

func TestHTTP_CheckoutConcurrentRace(t *testing.T) {
	router, _ := setupTestServer()
	cartID := createCartWithItemForTest(t, router)

	const workers = 8
	start := make(chan struct{})
	codes := make(chan int, workers)
	var wg sync.WaitGroup

	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			<-start
			req := httptest.NewRequest(http.MethodPost, "/api/v1/orders/checkout", bytes.NewBufferString(`{"cart_id":"`+cartID+`"}`))
			req.Header.Set("Idempotency-Key", fmt.Sprintf("race-key-%d", idx))
			rec := httptest.NewRecorder()
			router.ServeHTTP(rec, req)
			codes <- rec.Code
		}(i)
	}

	close(start)
	wg.Wait()
	close(codes)

	var createdCount, badReqCount int
	for code := range codes {
		switch code {
		case http.StatusCreated:
			createdCount++
		case http.StatusBadRequest:
			badReqCount++
		default:
			t.Fatalf("unexpected HTTP status %d", code)
		}
	}

	if createdCount != 1 {
		t.Errorf("expected exactly 1 response with 201 Created, got %d", createdCount)
	}
	if badReqCount != workers-1 {
		t.Errorf("expected %d responses with 400 Bad Request, got %d", workers-1, badReqCount)
	}
}
