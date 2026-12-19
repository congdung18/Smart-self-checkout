package postgres_test

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"smart-self-checkout/internal/adapter/vietqr"
	"smart-self-checkout/internal/domain"
	handler "smart-self-checkout/internal/handler/http"
	"smart-self-checkout/internal/repository/postgres"
	"smart-self-checkout/internal/service"
)

var testSeq atomic.Int64

func nextID(prefix string) string {
	seq := testSeq.Add(1)
	return fmt.Sprintf("%s-%d-%d", prefix, time.Now().UnixNano(), seq)
}

func openTestPool(t *testing.T) *pgxpool.Pool {
	t.Helper()
	dbURL := os.Getenv("DATABASE_URL")
	if dbURL == "" {
		if os.Getenv("CI") == "true" {
			t.Fatal("DATABASE_URL is required for PostgreSQL integration tests in CI")
		}
		t.Skip("DATABASE_URL not set; skipping PostgreSQL integration tests")
	}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	pool, err := postgres.NewPool(ctx, dbURL, &postgres.PoolConfig{
		MaxConns: 20,
		MinConns: 2,
	})
	if err != nil {
		t.Fatalf("failed to create postgres pool: %v", err)
	}
	t.Cleanup(pool.Close)

	if err := pool.Ping(ctx); err != nil {
		t.Fatalf("PostgreSQL not reachable: %v", err)
	}

	var migrated bool
	err = pool.QueryRow(ctx, `
		SELECT EXISTS (
			SELECT 1 FROM information_schema.columns
			WHERE table_schema = 'public' AND table_name = 'orders' AND column_name = 'idempotency_key'
		)
	`).Scan(&migrated)
	if err != nil {
		t.Fatalf("failed to check PostgreSQL schema: %v", err)
	}
	if !migrated {
		t.Fatal("PostgreSQL schema not migrated (missing orders.idempotency_key)")
	}

	return pool
}

type testEnv struct {
	t           *testing.T
	pool        *pgxpool.Pool
	txManager   *postgres.TxManager
	productRepo *postgres.ProductRepository
	cartRepo    *postgres.CartRepository
	orderRepo   *postgres.OrderRepository
	paymentRepo *postgres.PaymentRepository
	cartSvc     *service.CartService
	paymentSvc  *service.PaymentService
	orderSvc    *service.OrderService
	router      http.Handler
	hmacSecret  string
	exitSecret  string

	mu       sync.Mutex
	products []string
	carts    []string
	orders   []string
}

func newTestEnv(t *testing.T, pool *pgxpool.Pool, opts ...service.OrderServiceOption) *testEnv {
	t.Helper()
	secrets := make([]byte, 2*sha256.Size)
	if _, err := rand.Read(secrets); err != nil {
		t.Fatal(err)
	}
	hmacSecret := hex.EncodeToString(secrets[:sha256.Size])
	exitSecret := hex.EncodeToString(secrets[sha256.Size:])

	txMgr := postgres.NewTxManager(pool)
	pRepo := postgres.NewProductRepository(pool)
	cRepo := postgres.NewCartRepository(pool)
	oRepo := postgres.NewOrderRepository(pool)
	payRepo := postgres.NewPaymentRepository(pool)
	vq := vietqr.NewGenerator("970436", "0000000000", "TEST STORE")

	cartSvc := service.NewCartService(cRepo, pRepo, service.WithCartTxManager(txMgr))
	paySvc := service.NewPaymentService(oRepo, pRepo, payRepo, txMgr, hmacSecret, service.WithExitQRSecret(exitSecret))
	opts = append(opts, service.WithPaymentRepo(payRepo), service.WithPaymentFulfiller(paySvc))
	orderSvc := service.NewOrderService(
		oRepo, cRepo, pRepo, vq, txMgr, exitSecret,
		opts...,
	)

	router := handler.NewRouter(
		handler.NewCartHandler(cartSvc),
		handler.NewOrderHandler(orderSvc),
		handler.NewWebhookHandler(paySvc),
	)

	env := &testEnv{
		t:           t,
		pool:        pool,
		txManager:   txMgr,
		productRepo: pRepo,
		cartRepo:    cRepo,
		orderRepo:   oRepo,
		paymentRepo: payRepo,
		cartSvc:     cartSvc,
		paymentSvc:  paySvc,
		orderSvc:    orderSvc,
		router:      router,
		hmacSecret:  hmacSecret,
		exitSecret:  exitSecret,
	}

	t.Cleanup(func() {
		env.mu.Lock()
		cartIDs := append([]string(nil), env.carts...)
		orderIDs := append([]string(nil), env.orders...)
		barcodes := append([]string(nil), env.products...)
		env.mu.Unlock()

		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()

		if len(orderIDs) > 0 || len(cartIDs) > 0 {
			_, _ = pool.Exec(ctx, `
				DELETE FROM payment_transactions
				WHERE order_id = ANY($1)
				   OR order_id IN (SELECT id FROM orders WHERE cart_id = ANY($2))
			`, orderIDs, cartIDs)
			_, _ = pool.Exec(ctx, `DELETE FROM orders WHERE id = ANY($1) OR cart_id = ANY($2)`, orderIDs, cartIDs)
		}
		if len(cartIDs) > 0 {
			_, _ = pool.Exec(ctx, `DELETE FROM carts WHERE id = ANY($1)`, cartIDs)
		}
		if len(barcodes) > 0 {
			_, _ = pool.Exec(ctx, `DELETE FROM products WHERE barcode = ANY($1)`, barcodes)
		}
	})

	return env
}

func (e *testEnv) trackCart(id string) {
	if id == "" {
		return
	}
	e.mu.Lock()
	e.carts = append(e.carts, id)
	e.mu.Unlock()
}

func (e *testEnv) trackOrder(id string) {
	if id == "" {
		return
	}
	e.mu.Lock()
	e.orders = append(e.orders, id)
	e.mu.Unlock()
}

func (e *testEnv) insertProduct(price, stock int, isActive bool) string {
	e.t.Helper()
	barcode := nextID("TPRD")
	_, err := e.pool.Exec(context.Background(), `
		INSERT INTO products (barcode, name, price, stock, is_active)
		VALUES ($1, $2, $3, $4, $5)
	`, barcode, "Test Product "+barcode, price, stock, isActive)
	if err != nil {
		e.t.Fatalf("failed to insert test product: %v", err)
	}
	e.mu.Lock()
	e.products = append(e.products, barcode)
	e.mu.Unlock()
	return barcode
}

func (e *testEnv) createCartWithItem(barcode string, qty int) string {
	e.t.Helper()
	cart, err := e.cartSvc.CreateCart(context.Background(), "STORE-INT")
	if err != nil {
		e.t.Fatalf("CreateCart failed: %v", err)
	}
	e.trackCart(cart.CartID)
	if _, err := e.cartSvc.AddItem(context.Background(), cart.CartID, barcode, qty); err != nil {
		e.t.Fatalf("AddItem failed: %v", err)
	}
	return cart.CartID
}

func (e *testEnv) postSignedWebhook(payload string) *httptest.ResponseRecorder {
	e.t.Helper()
	mac := hmac.New(sha256.New, []byte(e.hmacSecret))
	mac.Write([]byte(payload))
	req := httptest.NewRequest(http.MethodPost, "/api/v1/webhooks/payment", bytes.NewBufferString(payload))
	req.Header.Set("X-Signature", hex.EncodeToString(mac.Sum(nil)))
	rec := httptest.NewRecorder()
	e.router.ServeHTTP(rec, req)
	return rec
}

func (e *testEnv) newPendingOrder(cartID, idempKey string, amount int, items []domain.OrderItem) *domain.Order {
	e.t.Helper()
	now := time.Now()
	ord := &domain.Order{
		ID: nextID("ORD"), CartID: cartID, IdempotencyKey: idempKey,
		TotalAmount: amount, Status: domain.StatusPending,
		CreatedAt: now, ExpiresAt: now.Add(5 * time.Minute),
	}
	e.trackOrder(ord.ID)
	if len(items) > 0 {
		for i := range items {
			items[i].OrderID = ord.ID
		}
		if err := e.orderRepo.CreateOrder(context.Background(), ord, items); err != nil {
			e.t.Fatalf("CreateOrder(%s) failed: %v", ord.ID, err)
		}
	}
	return ord
}

func TestPostgres_FullLifecycleAndSnapshot(t *testing.T) {
	pool := openTestPool(t)
	env := newTestEnv(t, pool)
	ctx := context.Background()

	barcode := env.insertProduct(15000, 20, true)
	cartID := env.createCartWithItem(barcode, 2)

	if _, err := env.cartSvc.UpdateItemQuantity(ctx, cartID, barcode, 3); err != nil {
		t.Fatalf("UpdateItemQuantity failed: %v", err)
	}

	idempKey := nextID("IDEMP")
	res1, err := env.orderSvc.Checkout(ctx, cartID, idempKey)
	if err != nil {
		t.Fatalf("Checkout failed: %v", err)
	}
	env.trackOrder(res1.OrderID)
	if res1.IsReplay || res1.TotalAmount != 45000 || res1.Status != domain.StatusPending {
		t.Fatalf("unexpected checkout result: %+v", res1)
	}

	// Idempotent retry returns same OrderID
	res2, err := env.orderSvc.Checkout(ctx, cartID, idempKey)
	if err != nil || !res2.IsReplay || res2.OrderID != res1.OrderID {
		t.Fatalf("expected replay of %s, got err=%v res=%+v", res1.OrderID, err, res2)
	}

	// Mutate product price AFTER checkout to verify order_items snapshot remains frozen at 15000
	if _, err := pool.Exec(ctx, `UPDATE products SET price = 99000 WHERE barcode = $1`, barcode); err != nil {
		t.Fatalf("failed updating product price: %v", err)
	}

	txID := nextID("TX")
	tok, err := env.paymentSvc.ProcessWebhook(ctx, service.WebhookPayload{
		OrderID:       res1.OrderID,
		Amount:        45000,
		TransactionID: txID,
	})
	if err != nil || tok == "" {
		t.Fatalf("ProcessWebhook failed: %v", err)
	}

	status, err := env.orderSvc.GetStatus(ctx, res1.OrderID)
	if err != nil || status.Status != domain.StatusPaid || status.Receipt == nil || status.Receipt.ExitQRPayload != tok {
		t.Fatalf("unexpected GetStatus after payment: err=%v status=%+v", err, status)
	}

	// Stock decremented from 20 to 17
	prod, err := env.productRepo.GetByBarcode(ctx, barcode)
	if err != nil || prod.Stock != 17 {
		t.Errorf("expected stock 17, got %+v err=%v", prod, err)
	}

	// Frozen snapshot check
	ord, items, err := env.orderRepo.GetWithItems(ctx, res1.OrderID)
	if err != nil || ord.TotalAmount != 45000 || len(items) != 1 || items[0].UnitPrice != 15000 {
		t.Errorf("unexpected frozen order snapshot: ord=%+v items=%+v err=%v", ord, items, err)
	}
}

func TestPostgres_ConstraintMappingsAndNegativeStock(t *testing.T) {
	pool := openTestPool(t)
	env := newTestEnv(t, pool)
	ctx := context.Background()

	// 1. Negative stock allowed per Phase 1 spec; missing barcode -> ErrProductNotFound
	barcode := env.insertProduct(10000, 1, true)
	if err := env.productRepo.DecrementStock(ctx, barcode, 3); err != nil {
		t.Fatalf("expected negative stock decrement to succeed, got %v", err)
	}
	prod, err := env.productRepo.GetByBarcode(ctx, barcode)
	if err != nil || prod.Stock != -2 {
		t.Errorf("expected stock -2, got %+v err=%v", prod, err)
	}
	if err := env.productRepo.DecrementStock(ctx, "MISSING-BARCODE", 1); !errors.Is(err, domain.ErrProductNotFound) {
		t.Errorf("expected ErrProductNotFound, got %v", err)
	}

	// 2. Direct 23505 mappings on OrderRepository & PaymentRepository
	cart1 := env.createCartWithItem(barcode, 1)
	cart2 := env.createCartWithItem(barcode, 1)
	idemp := nextID("IDEMP-UQ")
	ord1 := &domain.Order{
		ID: nextID("ORD"), CartID: cart1, IdempotencyKey: idemp,
		TotalAmount: 10000, Status: domain.StatusPending,
		CreatedAt: time.Now(), ExpiresAt: time.Now().Add(5 * time.Minute),
	}
	env.trackOrder(ord1.ID)
	if err := env.orderRepo.CreateOrder(ctx, ord1, nil); err != nil {
		t.Fatalf("CreateOrder 1 failed: %v", err)
	}

	// Duplicate idempotency_key -> ErrIdempotencyKeyConflict
	ordDupKey := &domain.Order{
		ID: nextID("ORD"), CartID: cart2, IdempotencyKey: idemp,
		TotalAmount: 10000, Status: domain.StatusPending,
		CreatedAt: time.Now(), ExpiresAt: time.Now().Add(5 * time.Minute),
	}
	env.trackOrder(ordDupKey.ID)
	if err := env.orderRepo.CreateOrder(ctx, ordDupKey, nil); !errors.Is(err, domain.ErrIdempotencyKeyConflict) {
		t.Errorf("expected ErrIdempotencyKeyConflict on uq_orders_idempotency_key, got %v", err)
	}

	// Duplicate active cart_id -> ErrCartCheckedOut
	ordDupCart := &domain.Order{
		ID: nextID("ORD"), CartID: cart1,
		TotalAmount: 10000, Status: domain.StatusPending,
		CreatedAt: time.Now(), ExpiresAt: time.Now().Add(5 * time.Minute),
	}
	env.trackOrder(ordDupCart.ID)
	if err := env.orderRepo.CreateOrder(ctx, ordDupCart, nil); !errors.Is(err, domain.ErrCartCheckedOut) {
		t.Errorf("expected ErrCartCheckedOut on uq_orders_active_cart, got %v", err)
	}

	// Duplicate payment_transactions PK -> ErrDuplicateCallback
	txID := nextID("TX-UQ")
	txRec := &domain.PaymentTransaction{
		ID: txID, OrderID: ord1.ID, Provider: domain.ProviderVietQR,
		Amount: 10000, ReferenceMemo: ord1.ID, Status: domain.PaymentStatusSuccess, CreatedAt: time.Now(),
	}
	if err := env.paymentRepo.CreateTransaction(ctx, txRec); err != nil {
		t.Fatalf("CreateTransaction 1 failed: %v", err)
	}
	if err := env.paymentRepo.CreateTransaction(ctx, txRec); !errors.Is(err, domain.ErrDuplicateCallback) {
		t.Errorf("expected ErrDuplicateCallback on duplicate payment_transactions PK, got %v", err)
	}
}

func TestPostgres_CancelExpiredCommitsAndSweepQuery(t *testing.T) {
	pool := openTestPool(t)
	env := newTestEnv(t, pool)
	ctx := context.Background()

	barcode := env.insertProduct(10000, 10, true)
	c1 := env.createCartWithItem(barcode, 1)
	c2 := env.createCartWithItem(barcode, 1)

	o1, err := env.orderSvc.Checkout(ctx, c1, nextID("IDEMP"))
	if err != nil {
		t.Fatalf("checkout o1 failed: %v", err)
	}
	env.trackOrder(o1.OrderID)

	o2, err := env.orderSvc.Checkout(ctx, c2, nextID("IDEMP"))
	if err != nil {
		t.Fatalf("checkout o2 failed: %v", err)
	}
	env.trackOrder(o2.OrderID)

	// Force o1 to be expired in Postgres
	if _, err := pool.Exec(ctx, `UPDATE orders SET expires_at = NOW() - INTERVAL '5 minutes' WHERE id = $1`, o1.OrderID); err != nil {
		t.Fatalf("failed expiring o1: %v", err)
	}

	// CancelOrder on expired o1 must return ErrOrderExpired AND commit EXPIRED status to DB
	if err := env.orderSvc.CancelOrder(ctx, o1.OrderID); !errors.Is(err, domain.ErrOrderExpired) {
		t.Fatalf("expected ErrOrderExpired, got %v", err)
	}

	freshO1, err := env.orderRepo.GetByID(ctx, o1.OrderID)
	if err != nil || freshO1.Status != domain.StatusExpired {
		t.Errorf("expected EXPIRED committed in PostgreSQL, got %+v err=%v", freshO1, err)
	}

	// Expire o2 as well and verify GetExpiredPendingOrders respects limit and skips already-EXPIRED o1
	if _, err := pool.Exec(ctx, `UPDATE orders SET expires_at = NOW() - INTERVAL '3 minutes' WHERE id = $1`, o2.OrderID); err != nil {
		t.Fatalf("failed expiring o2: %v", err)
	}
	expiredList, err := env.orderRepo.GetExpiredPendingOrders(ctx, time.Now(), 100)
	if err != nil {
		t.Fatalf("GetExpiredPendingOrders failed: %v", err)
	}
	var foundO1, foundO2 bool
	for _, ord := range expiredList {
		if ord.ID == o1.OrderID {
			foundO1 = true
		}
		if ord.ID == o2.OrderID {
			foundO2 = true
		}
	}
	if foundO1 || !foundO2 {
		t.Errorf("expected o1 excluded (already EXPIRED) and o2 included, got foundO1=%v foundO2=%v", foundO1, foundO2)
	}
}

func TestPostgres_ConcurrentCheckoutsAndOverflow(t *testing.T) {
	pool := openTestPool(t)
	env := newTestEnv(t, pool)
	ctx := context.Background()

	barcode := env.insertProduct(10000, 100, true)

	t.Run("distinct keys create single order", func(t *testing.T) {
		cartID := env.createCartWithItem(barcode, 2)
		const workers = 10
		start := make(chan struct{})
		errs := make(chan error, workers)
		var wg sync.WaitGroup

		for i := 0; i < workers; i++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				<-start
				res, err := env.orderSvc.Checkout(ctx, cartID, nextID("CONC-DIFF"))
				if res != nil {
					env.trackOrder(res.OrderID)
				}
				errs <- err
			}()
		}
		close(start)
		wg.Wait()
		close(errs)

		var okCnt, checkedOutCnt int
		for err := range errs {
			switch {
			case err == nil:
				okCnt++
			case errors.Is(err, domain.ErrCartCheckedOut):
				checkedOutCnt++
			default:
				t.Fatalf("unexpected error: %v", err)
			}
		}
		if okCnt != 1 || checkedOutCnt != workers-1 {
			t.Errorf("expected 1 ok and %d ErrCartCheckedOut, got ok=%d checkedOut=%d", workers-1, okCnt, checkedOutCnt)
		}

		var dbCount int
		if err := pool.QueryRow(ctx, `SELECT COUNT(*) FROM orders WHERE cart_id = $1`, cartID).Scan(&dbCount); err != nil || dbCount != 1 {
			t.Errorf("expected 1 order row in DB for %s, got %d err=%v", cartID, dbCount, err)
		}
	})

	t.Run("same idempotency key converges to single order", func(t *testing.T) {
		cartID := env.createCartWithItem(barcode, 2)
		sharedKey := nextID("CONC-SAME")
		const workers = 10
		start := make(chan struct{})
		orderIDs := make(chan string, workers)
		var wg sync.WaitGroup

		for i := 0; i < workers; i++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				<-start
				res, err := env.orderSvc.Checkout(ctx, cartID, sharedKey)
				if err != nil {
					t.Errorf("expected concurrent retry with same key to succeed, got %v", err)
					return
				}
				env.trackOrder(res.OrderID)
				orderIDs <- res.OrderID
			}()
		}
		close(start)
		wg.Wait()
		close(orderIDs)

		var first string
		for id := range orderIDs {
			if first == "" {
				first = id
			} else if id != first {
				t.Errorf("expected all responses to match %s, got %s", first, id)
			}
		}

		var dbCount int
		if err := pool.QueryRow(ctx, `SELECT COUNT(*) FROM orders WHERE cart_id = $1`, cartID).Scan(&dbCount); err != nil || dbCount != 1 {
			t.Errorf("expected 1 order row in DB, got %d err=%v", dbCount, err)
		}
	})

	t.Run("concurrent AddItem overflow serialized cleanly", func(t *testing.T) {
		cart, err := env.cartSvc.CreateCart(ctx, "STORE-OV")
		if err != nil {
			t.Fatalf("CreateCart failed: %v", err)
		}
		env.trackCart(cart.CartID)

		const workers = 5
		start := make(chan struct{})
		errs := make(chan error, workers)
		var wg sync.WaitGroup

		for i := 0; i < workers; i++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				<-start
				_, e := env.cartSvc.AddItem(ctx, cart.CartID, barcode, 60000)
				errs <- e
			}()
		}
		close(start)
		wg.Wait()
		close(errs)

		var okCnt, ovCnt int
		for e := range errs {
			switch {
			case e == nil:
				okCnt++
			case errors.Is(e, domain.ErrCartOverflow):
				ovCnt++
			default:
				t.Fatalf("unexpected AddItem error: %v", e)
			}
		}
		if okCnt != 3 || ovCnt != 2 {
			t.Errorf("expected 3 ok and 2 ErrCartOverflow, got ok=%d ov=%d", okCnt, ovCnt)
		}

		sum, err := env.cartRepo.GetCartSummary(ctx, cart.CartID)
		if err != nil || sum.TotalAmount != 1800000000 {
			t.Errorf("expected valid summary total 1800000000, got %+v err=%v", sum, err)
		}
	})
}

func TestPostgres_ConcurrentWebhooksCrossOrderAndCancelRace(t *testing.T) {
	pool := openTestPool(t)
	env := newTestEnv(t, pool)
	ctx := context.Background()

	barcode := env.insertProduct(10000, 50, true)

	// 1. Concurrent 5-way webhooks with distinct transaction_ids on same order -> stock decremented once
	c1 := env.createCartWithItem(barcode, 2)
	o1, err := env.orderSvc.Checkout(ctx, c1, nextID("IDEMP"))
	if err != nil {
		t.Fatalf("checkout o1 failed: %v", err)
	}
	env.trackOrder(o1.OrderID)

	startWh := make(chan struct{})
	tokens := make(chan string, 5)
	var wgWh sync.WaitGroup
	for i := 0; i < 5; i++ {
		wgWh.Add(1)
		go func() {
			defer wgWh.Done()
			<-startWh
			tok, e := env.paymentSvc.ProcessWebhook(ctx, service.WebhookPayload{
				OrderID:       o1.OrderID,
				Amount:        20000,
				TransactionID: nextID("TX-RACE"),
			})
			if e != nil {
				t.Errorf("unexpected webhook error: %v", e)
				return
			}
			tokens <- tok
		}()
	}
	close(startWh)
	wgWh.Wait()
	close(tokens)

	var firstTok string
	for tok := range tokens {
		if firstTok == "" {
			firstTok = tok
		} else if tok != firstTok {
			t.Errorf("expected identical ExitQR across concurrent webhooks, got %q vs %q", tok, firstTok)
		}
	}

	prod, _ := env.productRepo.GetByBarcode(ctx, barcode)
	if prod.Stock != 48 {
		t.Errorf("expected stock decremented once from 50 to 48, got %d", prod.Stock)
	}

	// 2. Concurrent cross-order transaction_id replay via HTTP router
	cA := env.createCartWithItem(barcode, 1)
	oA, _ := env.orderSvc.Checkout(ctx, cA, nextID("IDEMP"))
	env.trackOrder(oA.OrderID)

	cB := env.createCartWithItem(barcode, 1)
	oB, _ := env.orderSvc.Checkout(ctx, cB, nextID("IDEMP"))
	env.trackOrder(oB.OrderID)

	sharedTx := nextID("TX-SHARED")
	// First pay oA via HTTP, then replay on oB via HTTP
	if rec := env.postSignedWebhook(fmt.Sprintf(`{"order_id":"%s","amount":10000,"transaction_id":"%s"}`, oA.OrderID, sharedTx)); rec.Code != http.StatusOK {
		t.Fatalf("expected 200 paying oA, got %d (%s)", rec.Code, rec.Body.String())
	}
	if rec := env.postSignedWebhook(fmt.Sprintf(`{"order_id":"%s","amount":10000,"transaction_id":"%s"}`, oB.OrderID, sharedTx)); rec.Code != http.StatusConflict {
		t.Errorf("expected 409 Conflict on cross-order replay, got %d (%s)", rec.Code, rec.Body.String())
	}

	freshB, _ := env.orderRepo.GetByID(ctx, oB.OrderID)
	if freshB.Status != domain.StatusPending {
		t.Errorf("expected oB to remain PENDING after rejected replay, got %s", freshB.Status)
	}

	// 3. Concurrent CancelOrder vs ProcessWebhook on oB (still PENDING)
	startCW := make(chan struct{})
	var cancelErr, whErr error
	var wgCW sync.WaitGroup
	wgCW.Add(2)
	go func() {
		defer wgCW.Done()
		<-startCW
		cancelErr = env.orderSvc.CancelOrder(ctx, oB.OrderID)
	}()
	go func() {
		defer wgCW.Done()
		<-startCW
		_, whErr = env.paymentSvc.ProcessWebhook(ctx, service.WebhookPayload{
			OrderID:       oB.OrderID,
			Amount:        10000,
			TransactionID: nextID("TX-CW"),
		})
	}()
	close(startCW)
	wgCW.Wait()

	cancelWon := cancelErr == nil && errors.Is(whErr, domain.ErrInvalidOrderState)
	whWon := whErr == nil && errors.Is(cancelErr, domain.ErrInvalidOrderState)
	if !cancelWon && !whWon {
		t.Errorf("expected mutually exclusive Cancel vs Webhook outcome, got cancelErr=%v whErr=%v", cancelErr, whErr)
	}

	prodAfter, _ := env.productRepo.GetByBarcode(ctx, barcode)
	expectedStock := 47 // 48 - 1 (oA)
	if whWon {
		expectedStock = 46
	}
	if prodAfter.Stock != expectedStock {
		t.Errorf("expected stock %d, got %d (whWon=%v)", expectedStock, prodAfter.Stock, whWon)
	}
}

func TestPostgres_CrossFlowConcurrencyAndEdgeCases(t *testing.T) {
	pool := openTestPool(t)
	env := newTestEnv(t, pool)
	ctx := context.Background()

	barcode := env.insertProduct(10000, 30, true)

	// 1. MarkExpiredIfPending does NOT overwrite PAID orders
	cPaid := env.createCartWithItem(barcode, 1)
	oPaid, err := env.orderSvc.Checkout(ctx, cPaid, nextID("IDEMP"))
	if err != nil {
		t.Fatalf("checkout cPaid failed: %v", err)
	}
	env.trackOrder(oPaid.OrderID)
	if _, err := env.paymentSvc.ProcessWebhook(ctx, service.WebhookPayload{
		OrderID: oPaid.OrderID, Amount: 10000, TransactionID: nextID("TX-PAID"),
	}); err != nil {
		t.Fatalf("ProcessWebhook failed: %v", err)
	}
	updated, err := env.orderRepo.MarkExpiredIfPending(ctx, oPaid.OrderID)
	if err != nil || updated {
		t.Errorf("expected MarkExpiredIfPending=false on PAID order, got updated=%v err=%v", updated, err)
	}
	freshPaid, _ := env.orderRepo.GetByID(ctx, oPaid.OrderID)
	if freshPaid.Status != domain.StatusPaid || freshPaid.PaidAt == nil {
		t.Errorf("expected PAID order and PaidAt intact, got %+v", freshPaid)
	}

	// 2. Concurrent AbandonCart vs Checkout: mutually exclusive
	cAb := env.createCartWithItem(barcode, 1)
	startAC := make(chan struct{})
	var abErr, chkErr error
	var chkRes *domain.CheckoutResult
	var wgAC sync.WaitGroup
	wgAC.Add(2)
	go func() {
		defer wgAC.Done()
		<-startAC
		abErr = env.cartSvc.AbandonCart(ctx, cAb)
	}()
	go func() {
		defer wgAC.Done()
		<-startAC
		chkRes, chkErr = env.orderSvc.Checkout(ctx, cAb, nextID("IDEMP-AC"))
		if chkRes != nil {
			env.trackOrder(chkRes.OrderID)
		}
	}()
	close(startAC)
	wgAC.Wait()

	abWon := abErr == nil && errors.Is(chkErr, domain.ErrCartAbandoned)
	chkWon := chkErr == nil && errors.Is(abErr, domain.ErrCartCheckedOut)
	if !abWon && !chkWon {
		t.Errorf("expected mutually exclusive AbandonCart vs Checkout, got abErr=%v chkErr=%v", abErr, chkErr)
	}

	// Verify DB cart status matches winner
	dbCart, _ := env.cartRepo.GetCart(ctx, cAb)
	if chkWon && dbCart.Status != domain.CartStatusCheckedOut {
		t.Errorf("expected CHECKED_OUT in DB when Checkout won, got %s", dbCart.Status)
	}
	if abWon && dbCart.Status != domain.CartStatusAbandoned {
		t.Errorf("expected ABANDONED in DB when AbandonCart won, got %s", dbCart.Status)
	}

	// 3. Concurrent AddItem vs Checkout: order_items matches final cart_items
	cItem := env.createCartWithItem(barcode, 1)
	b2 := env.insertProduct(5000, 10, true)
	startIC := make(chan struct{})
	var addErr, chkItemErr error
	var chkItemRes *domain.CheckoutResult
	var wgIC sync.WaitGroup
	wgIC.Add(2)
	go func() {
		defer wgIC.Done()
		<-startIC
		_, addErr = env.cartSvc.AddItem(ctx, cItem, b2, 2)
	}()
	go func() {
		defer wgIC.Done()
		<-startIC
		chkItemRes, chkItemErr = env.orderSvc.Checkout(ctx, cItem, nextID("IDEMP-IC"))
		if chkItemRes != nil {
			env.trackOrder(chkItemRes.OrderID)
		}
	}()
	close(startIC)
	wgIC.Wait()
	if chkItemErr != nil {
		t.Fatalf("expected Checkout to succeed in AddItem vs Checkout race, got %v", chkItemErr)
	}
	if addErr != nil && !errors.Is(addErr, domain.ErrCartCheckedOut) {
		t.Fatalf("expected either nil or ErrCartCheckedOut for AddItem, got %v", addErr)
	}
	cartSum, _ := env.cartRepo.GetCartSummary(ctx, cItem)
	ordRec, _, _ := env.orderRepo.GetWithItems(ctx, chkItemRes.OrderID)
	if ordRec.TotalAmount != cartSum.TotalAmount {
		t.Errorf("expected order total (%d) to match final cart total (%d)", ordRec.TotalAmount, cartSum.TotalAmount)
	}

	// 4. Multi-byte UTF-8 100-rune Idempotency-Key works in PostgreSQL VARCHAR(128)
	cUni := env.createCartWithItem(barcode, 1)
	uniKey := strings.Repeat("Ă", 100) + nextID("")
	if len(uniKey) > 128 {
		// Trim to exact 115 runes (still > 128 bytes because of 100 2-byte "Ă" runes)
		runes := []rune(uniKey)
		uniKey = string(runes[:115])
	}
	resUni, err := env.orderSvc.Checkout(ctx, cUni, uniKey)
	if err != nil {
		t.Fatalf("expected multi-byte UTF-8 Idempotency-Key (%d bytes) to succeed, got %v", len(uniKey), err)
	}
	env.trackOrder(resUni.OrderID)

	// 5. 0-VND promotional item paid via webhook amount=0
	freeBarcode := env.insertProduct(0, 5, true)
	cZero := env.createCartWithItem(freeBarcode, 2)
	oZero, err := env.orderSvc.Checkout(ctx, cZero, nextID("IDEMP-ZERO"))
	if err != nil || oZero.TotalAmount != 0 {
		t.Fatalf("expected 0-VND checkout to succeed, got err=%v res=%+v", err, oZero)
	}
	env.trackOrder(oZero.OrderID)
	zeroPayload := fmt.Sprintf(`{"order_id":"%s","amount":0,"transaction_id":"%s"}`, oZero.OrderID, nextID("TX-ZERO"))
	if rec := env.postSignedWebhook(zeroPayload); rec.Code != http.StatusOK {
		t.Errorf("expected 200 OK paying 0-VND order via webhook, got %d (%s)", rec.Code, rec.Body.String())
	}

	// 6. FulfillPayment on expired PENDING order persists EXPIRED in PostgreSQL
	cExp := env.createCartWithItem(barcode, 1)
	oExp, _ := env.orderSvc.Checkout(ctx, cExp, nextID("IDEMP-EXP"))
	env.trackOrder(oExp.OrderID)
	_, _ = pool.Exec(ctx, `UPDATE orders SET expires_at = NOW() - INTERVAL '2 minutes' WHERE id = $1`, oExp.OrderID)
	if _, err := env.paymentSvc.ProcessWebhook(ctx, service.WebhookPayload{
		OrderID: oExp.OrderID, Amount: 10000, TransactionID: nextID("TX-EXP"),
	}); !errors.Is(err, domain.ErrOrderExpired) {
		t.Errorf("expected ErrOrderExpired, got %v", err)
	}
	freshExp, _ := env.orderRepo.GetByID(ctx, oExp.OrderID)
	if freshExp.Status != domain.StatusExpired {
		t.Errorf("expected EXPIRED committed in DB after expired webhook, got %s", freshExp.Status)
	}

	// 7. context.Canceled aborts transaction cleanly
	canceledCtx, cancel := context.WithCancel(ctx)
	cancel()
	cCancel := env.createCartWithItem(barcode, 1)
	if _, err := env.orderSvc.Checkout(canceledCtx, cCancel, nextID("IDEMP-CTX")); !errors.Is(err, context.Canceled) {
		t.Errorf("expected context.Canceled on canceled ctx checkout, got %v", err)
	}
	dbCancelCart, _ := env.cartRepo.GetCart(ctx, cCancel)
	if dbCancelCart.Status != domain.CartStatusActive {
		t.Errorf("expected cart to remain ACTIVE after canceled tx, got %s", dbCancelCart.Status)
	}
}

func TestPostgres_DeepCatalogDriftDeadlockTTLAndPoolChaos(t *testing.T) {
	pool := openTestPool(t)
	env := newTestEnv(t, pool)
	ctx := context.Background()

	// 1. Mid-session deactivation + price drift + Add->Remove->Re-add->Update->Checkout
	bActive := env.insertProduct(10000, 20, true)
	bTemp := env.insertProduct(7000, 20, true)

	cartID := env.createCartWithItem(bActive, 1)
	if _, err := env.cartSvc.AddItem(ctx, cartID, bTemp, 2); err != nil {
		t.Fatalf("AddItem bTemp failed: %v", err)
	}
	if _, err := env.cartSvc.RemoveItem(ctx, cartID, bTemp); err != nil {
		t.Fatalf("RemoveItem bTemp failed: %v", err)
	}
	if _, err := env.cartSvc.AddItem(ctx, cartID, bTemp, 1); err != nil {
		t.Fatalf("Re-add bTemp failed: %v", err)
	}

	// Admin updates bActive price 10000 -> 15000 and deactivates bTemp
	if _, err := pool.Exec(ctx, `UPDATE products SET price = 15000 WHERE barcode = $1`, bActive); err != nil {
		t.Fatalf("failed updating price: %v", err)
	}
	if _, err := pool.Exec(ctx, `UPDATE products SET is_active = FALSE WHERE barcode = $1`, bTemp); err != nil {
		t.Fatalf("failed deactivating bTemp: %v", err)
	}

	if _, err := env.cartSvc.UpdateItemQuantity(ctx, cartID, bTemp, 3); !errors.Is(err, domain.ErrProductInactive) {
		t.Errorf("expected ErrProductInactive updating deactivated item, got %v", err)
	}
	if _, err := env.orderSvc.Checkout(ctx, cartID, nextID("IDEMP-DEACT")); !errors.Is(err, domain.ErrProductInactive) {
		t.Errorf("expected ErrProductInactive checking out cart with deactivated item, got %v", err)
	}

	// Remove deactivated item -> Checkout now succeeds at NEW price 15000!
	if _, err := env.cartSvc.RemoveItem(ctx, cartID, bTemp); err != nil {
		t.Fatalf("RemoveItem deactivated item failed: %v", err)
	}
	if _, err := env.cartSvc.UpdateItemQuantity(ctx, cartID, bActive, 2); err != nil {
		t.Fatalf("UpdateItemQuantity bActive failed: %v", err)
	}
	resDrift, err := env.orderSvc.Checkout(ctx, cartID, nextID("IDEMP-DRIFT"))
	if err != nil || resDrift.TotalAmount != 30000 {
		t.Fatalf("expected checkout at updated price (2*15000=30000), got err=%v res=%+v", err, resDrift)
	}
	env.trackOrder(resDrift.OrderID)

	// 2. Deadlock prevention in multi-item DecrementStock with opposite insertion order
	b1 := env.insertProduct(1000, 100, true)
	b2 := env.insertProduct(1000, 100, true)
	if b1 > b2 {
		b1, b2 = b2, b1
	}
	for round := 0; round < 5; round++ {
		cAB := env.createCartWithItem(b1, 1)
		cBA := env.createCartWithItem(b2, 1)
		// Insert order_items in opposite id order (A,B vs B,A)
		oAB := env.newPendingOrder(cAB, "", 2000, []domain.OrderItem{
			{Barcode: b1, ProductName: "P1", UnitPrice: 1000, Quantity: 1, Subtotal: 1000},
			{Barcode: b2, ProductName: "P2", UnitPrice: 1000, Quantity: 1, Subtotal: 1000},
		})
		oBA := env.newPendingOrder(cBA, "", 2000, []domain.OrderItem{
			{Barcode: b2, ProductName: "P2", UnitPrice: 1000, Quantity: 1, Subtotal: 1000},
			{Barcode: b1, ProductName: "P1", UnitPrice: 1000, Quantity: 1, Subtotal: 1000},
		})

		startDL := make(chan struct{})
		var errAB, errBA error
		var wgDL sync.WaitGroup
		wgDL.Add(2)
		go func() {
			defer wgDL.Done()
			<-startDL
			_, errAB = env.paymentSvc.ProcessWebhook(ctx, service.WebhookPayload{OrderID: oAB.ID, Amount: 2000, TransactionID: nextID("TX-AB")})
		}()
		go func() {
			defer wgDL.Done()
			<-startDL
			_, errBA = env.paymentSvc.ProcessWebhook(ctx, service.WebhookPayload{OrderID: oBA.ID, Amount: 2000, TransactionID: nextID("TX-BA")})
		}()
		close(startDL)
		wgDL.Wait()
		if errAB != nil || errBA != nil {
			t.Fatalf("deadlock/error on round %d: errAB=%v errBA=%v", round, errAB, errBA)
		}
	}
	p1, _ := env.productRepo.GetByBarcode(ctx, b1)
	p2, _ := env.productRepo.GetByBarcode(ctx, b2)
	if p1.Stock != 90 || p2.Stock != 90 {
		t.Errorf("expected both stocks at 90 after 10 orders, got p1=%d p2=%d", p1.Stock, p2.Stock)
	}

	// 3. Cross-channel SimulatePayment <-> Webhook & Cancel -> GetStatus -> Retry Checkout
	cCross := env.createCartWithItem(b1, 1)
	oCross, _ := env.orderSvc.Checkout(ctx, cCross, nextID("IDEMP-CROSS"))
	env.trackOrder(oCross.OrderID)
	simRes, err := env.orderSvc.SimulatePayment(ctx, oCross.OrderID)
	if err != nil || simRes.Status != domain.StatusPaid {
		t.Fatalf("SimulatePayment failed: %v", err)
	}
	whTok, err := env.paymentSvc.ProcessWebhook(ctx, service.WebhookPayload{
		OrderID: oCross.OrderID, Amount: 1000, TransactionID: nextID("TX-AFTER-SIM"),
	})
	if err != nil || whTok != simRes.Receipt.ExitQRPayload {
		t.Errorf("expected webhook after SimulatePayment to return identical ExitQR, got err=%v tok=%q vs %q", err, whTok, simRes.Receipt.ExitQRPayload)
	}

	cCan := env.createCartWithItem(b1, 1)
	kCan := nextID("IDEMP-CAN")
	oCan, _ := env.orderSvc.Checkout(ctx, cCan, kCan)
	env.trackOrder(oCan.OrderID)
	if err := env.orderSvc.CancelOrder(ctx, oCan.OrderID); err != nil {
		t.Fatalf("CancelOrder failed: %v", err)
	}
	if st, err := env.orderSvc.GetStatus(ctx, oCan.OrderID); err != nil || st.Status != domain.StatusCancelled {
		t.Errorf("expected CANCELLED status, got err=%v st=%+v", err, st)
	}
	if rep, err := env.orderSvc.Checkout(ctx, cCan, kCan); err != nil || !rep.IsReplay || rep.Status != domain.StatusCancelled {
		t.Errorf("expected CANCELLED replay with same key, got err=%v rep=%+v", err, rep)
	}
	if _, err := env.orderSvc.Checkout(ctx, cCan, nextID("IDEMP-NEW")); !errors.Is(err, domain.ErrCartCheckedOut) {
		t.Errorf("expected ErrCartCheckedOut retrying cancelled cart with new key, got %v", err)
	}

	// 4. Live PostgreSQL TTLWorker multi-batch sweep (batchSize=2 with 5 expired orders)
	var expiredIDs []string
	for i := 0; i < 5; i++ {
		c := env.createCartWithItem(b1, 1)
		o, _ := env.orderSvc.Checkout(ctx, c, nextID("IDEMP-TTL"))
		env.trackOrder(o.OrderID)
		expiredIDs = append(expiredIDs, o.OrderID)
	}
	_, _ = pool.Exec(ctx, `UPDATE orders SET expires_at = NOW() - INTERVAL '5 minutes' WHERE id = ANY($1)`, expiredIDs)

	cFresh := env.createCartWithItem(b1, 1)
	oFresh, _ := env.orderSvc.Checkout(ctx, cFresh, nextID("IDEMP-FRESH"))
	env.trackOrder(oFresh.OrderID)

	ttlWorker := service.NewTTLWorker(env.orderRepo, 20*time.Millisecond, service.WithSweepBatchSize(2))
	ttlCtx, ttlCancel := context.WithCancel(ctx)
	ttlWorker.Start(ttlCtx)

	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		var pendingLeft int
		_ = pool.QueryRow(ctx, `SELECT COUNT(*) FROM orders WHERE id = ANY($1) AND status = 'PENDING'`, expiredIDs).Scan(&pendingLeft)
		if pendingLeft == 0 {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	ttlCancel()
	ttlWorker.Wait()

	var expiredCnt int
	_ = pool.QueryRow(ctx, `SELECT COUNT(*) FROM orders WHERE id = ANY($1) AND status = 'EXPIRED'`, expiredIDs).Scan(&expiredCnt)
	if expiredCnt != 5 {
		t.Errorf("expected all 5 expired orders swept to EXPIRED across batches, got %d", expiredCnt)
	}
	freshOrd, _ := env.orderRepo.GetByID(ctx, oFresh.OrderID)
	if freshOrd.Status != domain.StatusPending {
		t.Errorf("expected unexpired order to remain PENDING, got %s", freshOrd.Status)
	}

	// 5. Pool saturation (MaxConns=3 under 15 concurrent checkouts) & FK/CHECK errors
	smallPool, err := postgres.NewPool(ctx, os.Getenv("DATABASE_URL"), &postgres.PoolConfig{MaxConns: 3, MinConns: 1})
	if err != nil {
		t.Fatalf("failed creating small pool: %v", err)
	}
	defer smallPool.Close()

	smallEnv := newTestEnv(t, smallPool)
	var satCarts []string
	for i := 0; i < 15; i++ {
		cid := smallEnv.createCartWithItem(b1, 1)
		env.trackCart(cid)
		satCarts = append(satCarts, cid)
	}
	startSat := make(chan struct{})
	satErrs := make(chan error, 15)
	var wgSat sync.WaitGroup
	for _, cid := range satCarts {
		wgSat.Add(1)
		go func(cart string) {
			defer wgSat.Done()
			<-startSat
			res, e := smallEnv.orderSvc.Checkout(ctx, cart, nextID("IDEMP-SAT"))
			if res != nil {
				env.trackOrder(res.OrderID)
			}
			satErrs <- e
		}(cid)
	}
	close(startSat)
	wgSat.Wait()
	close(satErrs)
	for e := range satErrs {
		if e != nil {
			t.Errorf("expected burst checkout under MaxConns=3 to queue and succeed, got %v", e)
		}
	}

	// FK violation (23503) & CHECK violation (23514) return clean errors without panicking
	if err := env.cartRepo.AddItem(ctx, cFresh, "UNKNOWN-FK-BARCODE", 1); err == nil {
		t.Errorf("expected FK error adding unknown barcode directly in repo")
	}
	if _, err := pool.Exec(ctx, `INSERT INTO cart_items (cart_id, barcode, quantity) VALUES ($1, $2, -1)`, cFresh, b1); err == nil {
		t.Errorf("expected CHECK constraint error on negative quantity")
	}
}
