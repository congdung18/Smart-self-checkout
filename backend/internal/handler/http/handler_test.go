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
	"strings"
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
			IsActive:  true,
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

func (m *mockCartRepo) MarkCartAbandoned(ctx context.Context, cartID string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	c, ok := m.carts[cartID]
	if !ok {
		return domain.ErrCartNotFound
	}
	if c.Status != domain.CartStatusActive {
		return domain.ErrCartCheckedOut
	}
	c.Status = domain.CartStatusAbandoned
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

func (m *mockOrderRepo) MarkExpiredIfPending(ctx context.Context, orderID string) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	o, ok := m.orders[orderID]
	if !ok || o.Status != domain.StatusPending {
		return false, nil
	}
	o.Status = domain.StatusExpired
	return true, nil
}

func (m *mockOrderRepo) GetExpiredPendingOrders(ctx context.Context, now time.Time, limit int) ([]*domain.Order, error) {
	return nil, nil
}

type mockPaymentRepo struct {
	txs map[string]*domain.PaymentTransaction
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

	return handler.NewRouter(cartH, orderH, webhookH, handler.WithDemoPayment()), secret
}

func doHTTPReq(router http.Handler, method, target, body string, hdrs ...string) *httptest.ResponseRecorder {
	var r *bytes.Buffer
	if body != "" {
		r = bytes.NewBufferString(body)
	} else {
		r = bytes.NewBuffer(nil)
	}
	req := httptest.NewRequest(method, target, r)
	for i := 0; i+1 < len(hdrs); i += 2 {
		req.Header.Add(hdrs[i], hdrs[i+1])
	}
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	return rec
}

func decodeJSONMap(t *testing.T, rec *httptest.ResponseRecorder) map[string]any {
	t.Helper()
	var out map[string]any
	if err := json.NewDecoder(rec.Body).Decode(&out); err != nil {
		t.Fatalf("failed decoding response JSON (%s): %v", rec.Body.String(), err)
	}
	return out
}

func signWebhook(secret, body string) string {
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(body))
	return hex.EncodeToString(mac.Sum(nil))
}

func checkoutCartForTest(t *testing.T, router http.Handler, cartID string) string {
	t.Helper()
	rec := doHTTPReq(router, http.MethodPost, "/api/v1/orders/checkout", `{"cart_id":"`+cartID+`"}`)
	if rec.Code != http.StatusCreated {
		t.Fatalf("expected 201 Created on checkout, got %d (body: %s)", rec.Code, rec.Body.String())
	}
	return decodeJSONMap(t, rec)["order_id"].(string)
}

func TestHTTP_EndToEndFlow(t *testing.T) {
	router, secret := setupTestServer()

	// 1. POST /api/v1/carts -> add item -> checkout
	cartID := createCartWithItemForTest(t, router)
	orderID := checkoutCartForTest(t, router, cartID)

	// 2. GET /api/v1/orders/{id}/status (PENDING)
	if rec := doHTTPReq(router, http.MethodGet, "/api/v1/orders/"+orderID+"/status", ""); rec.Code != http.StatusOK {
		t.Fatalf("expected 200 OK on status, got %d", rec.Code)
	}

	// 3. POST /api/v1/webhooks/payment with HMAC
	webhookPayload := `{"order_id":"` + orderID + `","amount":20000,"transaction_id":"TX-1001"}`
	if rec := doHTTPReq(router, http.MethodPost, "/api/v1/webhooks/payment", webhookPayload, "X-Signature", signWebhook(secret, webhookPayload)); rec.Code != http.StatusOK {
		t.Fatalf("expected 200 OK on webhook, got %d (body: %s)", rec.Code, rec.Body.String())
	}

	// 4. GET /api/v1/orders/{id}/status (PAID with exit receipt)
	rec := doHTTPReq(router, http.MethodGet, "/api/v1/orders/"+orderID+"/status", "")
	paidStatusResp := decodeJSONMap(t, rec)
	if paidStatusResp["status"] != "PAID" || paidStatusResp["receipt"] == nil {
		t.Errorf("expected PAID status with exit_qr_payload receipt, got %+v", paidStatusResp)
	}
}

func TestHTTP_PayloadTooLarge(t *testing.T) {
	router, _ := setupTestServer()

	// Webhook with oversized payload > 64KB
	oversized := strings.Repeat("a", 70*1024)
	if rec := doHTTPReq(router, http.MethodPost, "/api/v1/webhooks/payment", oversized, "X-Signature", "some-sig"); rec.Code != http.StatusRequestEntityTooLarge {
		t.Errorf("expected 413 RequestEntityTooLarge on oversized webhook payload, got %d", rec.Code)
	}
}

func TestHTTP_InvalidOrderStateConflict(t *testing.T) {
	router, secret := setupTestServer()

	cartID := createCartWithItemForTest(t, router)
	orderID := checkoutCartForTest(t, router, cartID)

	if rec := doHTTPReq(router, http.MethodPost, "/api/v1/orders/"+orderID+"/cancel", ""); rec.Code != http.StatusOK {
		t.Fatalf("expected 200 OK on cancel, got %d", rec.Code)
	}

	// Webhook on CANCELLED order must return 409 Conflict (not 500)
	webhookPayload := `{"order_id":"` + orderID + `","amount":10000,"transaction_id":"TX-CANCEL-99"}`
	rec := doHTTPReq(router, http.MethodPost, "/api/v1/webhooks/payment", webhookPayload, "X-Signature", signWebhook(secret, webhookPayload))
	if rec.Code != http.StatusConflict {
		t.Errorf("expected 409 Conflict for webhook on cancelled order, got %d (body: %s)", rec.Code, rec.Body.String())
	}
}

func createCartWithItemForTest(t *testing.T, router http.Handler) string {
	t.Helper()
	rec := doHTTPReq(router, http.MethodPost, "/api/v1/carts", `{"store_id":"STORE-01"}`)
	if rec.Code != http.StatusCreated {
		t.Fatalf("expected 201 on create cart, got %d", rec.Code)
	}
	cartID := decodeJSONMap(t, rec)["cart_id"].(string)

	if rec := doHTTPReq(router, http.MethodPost, "/api/v1/carts/"+cartID+"/items", `{"barcode":"8934588012112","quantity":2}`); rec.Code != http.StatusOK {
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

func TestHTTP_ValidationAndCrossOrderReplay(t *testing.T) {
	router, secret := setupTestServer()

	// 1. store_id > 32 chars -> 400 Bad Request
	if rec := doHTTPReq(router, http.MethodPost, "/api/v1/carts", `{"store_id":"`+strings.Repeat("S", 33)+`"}`); rec.Code != http.StatusBadRequest {
		t.Errorf("expected 400 Bad Request for store_id > 32 chars, got %d (%s)", rec.Code, rec.Body.String())
	}

	// 2. Cart overflow -> 400 Bad Request and cart remains healthy
	cart1 := createCartWithItemForTest(t, router)
	if rec := doHTTPReq(router, http.MethodPost, "/api/v1/carts/"+cart1+"/items", `{"barcode":"8934588012112","quantity":300000}`); rec.Code != http.StatusBadRequest {
		t.Errorf("expected 400 Bad Request for quantity overflow, got %d (%s)", rec.Code, rec.Body.String())
	}
	if rec := doHTTPReq(router, http.MethodPost, "/api/v1/carts/"+cart1+"/items", `{"barcode":"8934588012112","quantity":1}`); rec.Code != http.StatusOK {
		t.Errorf("expected cart to remain usable (200 OK), got %d (%s)", rec.Code, rec.Body.String())
	}

	// 3. Checkout two orders (order1 paid, order2 unpaid)
	order1 := checkoutCartForTest(t, router, cart1)
	order2 := checkoutCartForTest(t, router, createCartWithItemForTest(t, router))

	// 4. Webhook validation, payment, and cross-order replay checks
	longTxBody := fmt.Sprintf(`{"order_id":"%s","amount":30000,"transaction_id":"%s"}`, order1, strings.Repeat("X", 65))
	payBody1 := fmt.Sprintf(`{"order_id":"%s","amount":30000,"transaction_id":"TX-VALID-01"}`, order1)
	replayBody2 := fmt.Sprintf(`{"order_id":"%s","amount":20000,"transaction_id":"TX-VALID-01"}`, order2)

	webhookCases := []struct {
		name     string
		body     string
		sig      string
		wantCode int
	}{
		{"transaction_id > 64 chars", longTxBody, signWebhook(secret, longTxBody), http.StatusBadRequest},
		{"valid payment order1", payBody1, signWebhook(secret, payBody1), http.StatusOK},
		{"cross-order transaction_id replay", replayBody2, signWebhook(secret, replayBody2), http.StatusConflict},
		{"missing X-Signature", replayBody2, "", http.StatusUnauthorized},
		{"invalid X-Signature", replayBody2, "deadbeef", http.StatusUnauthorized},
	}
	for _, tc := range webhookCases {
		var hdrs []string
		if tc.sig != "" {
			hdrs = []string{"X-Signature", tc.sig}
		}
		if rec := doHTTPReq(router, http.MethodPost, "/api/v1/webhooks/payment", tc.body, hdrs...); rec.Code != tc.wantCode {
			t.Errorf("%s: expected %d, got %d (%s)", tc.name, tc.wantCode, rec.Code, rec.Body.String())
		}
	}

	// 5. Cancel PAID order -> 409; abandon cart then checkout -> 400
	if rec := doHTTPReq(router, http.MethodPost, "/api/v1/orders/"+order1+"/cancel", ""); rec.Code != http.StatusConflict {
		t.Errorf("expected 409 Conflict cancelling PAID order, got %d (%s)", rec.Code, rec.Body.String())
	}
	cartAbandon := createCartWithItemForTest(t, router)
	if rec := doHTTPReq(router, http.MethodDelete, "/api/v1/carts/"+cartAbandon, ""); rec.Code != http.StatusOK {
		t.Fatalf("expected 200 abandoning cart, got %d", rec.Code)
	}
	if rec := doHTTPReq(router, http.MethodPost, "/api/v1/orders/checkout", `{"cart_id":"`+cartAbandon+`"}`); rec.Code != http.StatusBadRequest {
		t.Errorf("expected 400 checking out abandoned cart, got %d", rec.Code)
	}
}

func TestHTTP_RouterMiddlewareAndAllEndpoints(t *testing.T) {
	router, secret := setupTestServer()

	// 1. CORSMiddleware + RecovererMiddleware
	corsRouter := handler.CORSMiddleware("https://app.example.com, https://pos.example.com")(
		handler.RecovererMiddleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/panic" {
				panic("simulated handler panic")
			}
			handler.RespondJSON(w, http.StatusOK, map[string]string{"ok": "true"})
		})),
	)

	rec := doHTTPReq(corsRouter, http.MethodOptions, "/api/v1/orders/checkout", "", "Origin", "https://pos.example.com")
	if rec.Code != http.StatusOK || rec.Header().Get("Access-Control-Allow-Origin") != "https://pos.example.com" {
		t.Errorf("unexpected OPTIONS CORS response: code=%d origin=%q", rec.Code, rec.Header().Get("Access-Control-Allow-Origin"))
	}
	if allowHdr := rec.Header().Get("Access-Control-Allow-Headers"); !strings.Contains(allowHdr, "Idempotency-Key") || !strings.Contains(allowHdr, "X-Signature") {
		t.Errorf("expected Access-Control-Allow-Headers to contain Idempotency-Key and X-Signature, got %q", allowHdr)
	}
	if rec := doHTTPReq(corsRouter, http.MethodGet, "/ok", "", "Origin", "https://evil.example.com"); rec.Header().Get("Access-Control-Allow-Origin") != "https://app.example.com" {
		t.Errorf("expected fallback origin https://app.example.com, got %q", rec.Header().Get("Access-Control-Allow-Origin"))
	}
	if rec := doHTTPReq(corsRouter, http.MethodGet, "/panic", ""); rec.Code != http.StatusInternalServerError {
		t.Errorf("expected 500 on panic recovery, got %d", rec.Code)
	}

	// 2. Cart & Order endpoint matrix
	healthRec := doHTTPReq(router, http.MethodGet, "/health", "")
	if healthRec.Code != http.StatusOK || !strings.Contains(healthRec.Body.String(), `"UP"`) {
		t.Errorf("expected 200 UP on /health, got %d (%s)", healthRec.Code, healthRec.Body.String())
	}
	cartRec := doHTTPReq(router, http.MethodPost, "/api/v1/carts", "")
	if cartRec.Code != http.StatusCreated {
		t.Fatalf("expected 201 on empty body create cart, got %d", cartRec.Code)
	}
	cartID := decodeJSONMap(t, cartRec)["cart_id"].(string)
	orderPayID := checkoutCartForTest(t, router, createCartWithItemForTest(t, router))

	endpointCases := []struct {
		name     string
		method   string
		path     string
		body     string
		sig      bool
		wantCode int
		contains string
	}{
		{"unknown route", http.MethodGet, "/api/v1/does-not-exist", "", false, http.StatusNotFound, ""},
		{"malformed JSON cart", http.MethodPost, "/api/v1/carts", `{invalid`, false, http.StatusBadRequest, ""},
		{"missing barcode", http.MethodPost, "/api/v1/carts/" + cartID + "/items", `{"quantity":2}`, false, http.StatusBadRequest, ""},
		{"unknown barcode", http.MethodPost, "/api/v1/carts/" + cartID + "/items", `{"barcode":"UNKNOWN","quantity":1}`, false, http.StatusNotFound, ""},
		{"add valid item", http.MethodPost, "/api/v1/carts/" + cartID + "/items", `{"barcode":"8934588012112","quantity":2}`, false, http.StatusOK, ""},
		{"patch valid item", http.MethodPatch, "/api/v1/carts/" + cartID + "/items/8934588012112", `{"quantity":3}`, false, http.StatusOK, ""},
		{"patch bad JSON", http.MethodPatch, "/api/v1/carts/" + cartID + "/items/8934588012112", `{bad`, false, http.StatusBadRequest, ""},
		{"delete item", http.MethodDelete, "/api/v1/carts/" + cartID + "/items/8934588012112", "", false, http.StatusOK, ""},
		{"checkout missing cart_id", http.MethodPost, "/api/v1/orders/checkout", `{}`, false, http.StatusBadRequest, ""},
		{"checkout missing cart", http.MethodPost, "/api/v1/orders/checkout", `{"cart_id":"CRT-MISSING"}`, false, http.StatusNotFound, ""},
		{"status missing order", http.MethodGet, "/api/v1/orders/ORD-MISSING/status", "", false, http.StatusNotFound, ""},
		{"cancel missing order", http.MethodPost, "/api/v1/orders/ORD-MISSING/cancel", "", false, http.StatusNotFound, ""},
		{"demo /pay simulated", http.MethodPost, "/api/v1/orders/" + orderPayID + "/pay", `{"provider":"SIMULATED"}`, false, http.StatusOK, `"PAID"`},
		{"webhook bad JSON", http.MethodPost, "/api/v1/webhooks/payment", `{not-json`, true, http.StatusBadRequest, ""},
		{"webhook zero amount on non-zero order", http.MethodPost, "/api/v1/webhooks/payment", `{"order_id":"` + orderPayID + `","amount":0,"transaction_id":"TX-ZERO"}`, true, http.StatusBadRequest, ""},
	}
	for _, tc := range endpointCases {
		t.Run(tc.name, func(t *testing.T) {
			var hdrs []string
			if tc.sig {
				hdrs = []string{"X-Signature", signWebhook(secret, tc.body)}
			}
			rec := doHTTPReq(router, tc.method, tc.path, tc.body, hdrs...)
			if rec.Code != tc.wantCode {
				t.Errorf("expected %d, got %d (%s)", tc.wantCode, rec.Code, rec.Body.String())
			}
			if tc.contains != "" && !strings.Contains(rec.Body.String(), tc.contains) {
				t.Errorf("expected body to contain %s, got %s", tc.contains, rec.Body.String())
			}
		})
	}
}

func TestHTTP_AdditionalEdgeCases(t *testing.T) {
	router, secret := setupTestServer()

	rec := doHTTPReq(router, http.MethodPost, "/api/v1/carts", `{}`)
	if !strings.Contains(rec.Body.String(), `"items":[]`) {
		t.Errorf("expected non-null empty items array in CreateCart response, got %s", rec.Body.String())
	}
	cartID := decodeJSONMap(t, rec)["cart_id"].(string)

	prefix := `{"order_id":"ORD-404","amount":10000,"transaction_id":"TX-1","pad":"`
	suffix := `"}`
	padLen := handler.MaxWebhookPayloadBytes - len(prefix) - len(suffix)
	exact64KB := prefix + strings.Repeat("a", padLen) + suffix
	over64KB := prefix + strings.Repeat("a", padLen+1) + suffix
	negBody := `{"order_id":"ORD-1","amount":-100,"transaction_id":"TX-NEG"}`
	compact := `{"order_id":"ORD-1","amount":10000,"transaction_id":"TX-WS"}`
	spaced := `{"order_id": "ORD-1", "amount": 10000, "transaction_id": "TX-WS"}`

	if rec := doHTTPReq(router, http.MethodPost, "/api/v1/webhooks/payment", exact64KB, "X-Signature", signWebhook(secret, exact64KB)); rec.Code == http.StatusRequestEntityTooLarge {
		t.Errorf("expected exact 64KB webhook not to fail with 413, got 413")
	}

	edgeCases := []struct {
		name     string
		method   string
		path     string
		body     string
		hdrs     []string
		wantCode int
	}{
		{"trailing JSON garbage CreateCart", http.MethodPost, "/api/v1/carts", `{"store_id":"S1"} trailing`, nil, http.StatusBadRequest},
		{"whitespace barcode", http.MethodPost, "/api/v1/carts/" + cartID + "/items", `{"barcode":"   ","quantity":1}`, nil, http.StatusBadRequest},
		{"whitespace cart_id checkout", http.MethodPost, "/api/v1/orders/checkout", `{"cart_id":"   "}`, nil, http.StatusBadRequest},
		{"null cart_id checkout", http.MethodPost, "/api/v1/orders/checkout", `{"cart_id":null}`, nil, http.StatusBadRequest},
		{"trailing JSON checkout", http.MethodPost, "/api/v1/orders/checkout", `{"cart_id":"` + cartID + `"}{"extra":1}`, nil, http.StatusBadRequest},
		{"unsupported method 405", http.MethodGet, "/api/v1/orders/checkout", "", nil, http.StatusMethodNotAllowed},
		{"oversized JSON >1MB", http.MethodPost, "/api/v1/carts", `{"store_id":"` + strings.Repeat("A", handler.MaxJSONPayloadBytes+10) + `"}`, nil, http.StatusBadRequest},
		{"webhook over 64KB", http.MethodPost, "/api/v1/webhooks/payment", over64KB, []string{"X-Signature", signWebhook(secret, over64KB)}, http.StatusRequestEntityTooLarge},
		{"negative webhook amount", http.MethodPost, "/api/v1/webhooks/payment", negBody, []string{"X-Signature", signWebhook(secret, negBody)}, http.StatusBadRequest},
		{"uppercase hex X-Signature", http.MethodPost, "/api/v1/webhooks/payment", negBody, []string{"X-Signature", strings.ToUpper(signWebhook(secret, negBody))}, http.StatusUnauthorized},
		{"duplicate Idempotency-Key headers", http.MethodPost, "/api/v1/orders/checkout", `{"cart_id":"` + cartID + `"}`, []string{"Idempotency-Key", "k1", "Idempotency-Key", "k2"}, http.StatusBadRequest},
		{"unsupported /pay provider", http.MethodPost, "/api/v1/orders/ORD-1/pay", `{"provider":"INVALID"}`, nil, http.StatusBadRequest},
		{"whitespace URL barcode", http.MethodPatch, "/api/v1/carts/" + cartID + "/items/%20", `{"quantity":1}`, nil, http.StatusBadRequest},
		{"whitespace URL cart_id add item", http.MethodPost, "/api/v1/carts/%20/items", `{"barcode":"8934588012112","quantity":1}`, nil, http.StatusBadRequest},
		{"numeric JSON >MaxInt64", http.MethodPost, "/api/v1/carts/" + cartID + "/items", `{"barcode":"8934588012112","quantity":99999999999999999999999}`, nil, http.StatusBadRequest},
		{"numeric JSON float", http.MethodPost, "/api/v1/carts/" + cartID + "/items", `{"barcode":"8934588012112","quantity":1.5}`, nil, http.StatusBadRequest},
		{"numeric JSON scientific notation", http.MethodPost, "/api/v1/carts/" + cartID + "/items", `{"barcode":"8934588012112","quantity":1e5}`, nil, http.StatusBadRequest},
		{"raw-byte HMAC whitespace mismatch", http.MethodPost, "/api/v1/webhooks/payment", spaced, []string{"X-Signature", signWebhook(secret, compact)}, http.StatusUnauthorized},
	}
	for _, tc := range edgeCases {
		t.Run(tc.name, func(t *testing.T) {
			if rec := doHTTPReq(router, tc.method, tc.path, tc.body, tc.hdrs...); rec.Code != tc.wantCode {
				t.Errorf("expected %d, got %d (%s)", tc.wantCode, rec.Code, rec.Body.String())
			}
		})
	}
}
