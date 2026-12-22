package postgres_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"smart-self-checkout/internal/domain"
	handler "smart-self-checkout/internal/handler/http"
	"smart-self-checkout/internal/repository/postgres"
	"smart-self-checkout/internal/service"
	"smart-self-checkout/pkg/exitqr"
)

const exitPath = "/api/v1/exit-simulator/"

type exitFixture struct {
	*testEnv
	api             http.Handler
	id, qr, barcode string
}

func setupExit(t *testing.T) *exitFixture {
	t.Helper()
	return setupExitWithLimits(t, 500, 3*time.Second)
}

func setupExitWithLimits(t *testing.T, maxItems int, timeout time.Duration) *exitFixture {
	t.Helper()
	e := newTestEnv(t, openTestPool(t))
	code := e.insertProduct(100, 10, true)
	cart := e.createCartWithItem(code, 2)
	return paidExitFixture(t, e, cart, code, maxItems, timeout)
}

func paidExitFixture(t *testing.T, e *testEnv, cart, code string, maxItems int, timeout time.Duration) *exitFixture {
	t.Helper()
	ctx := context.Background()
	order, err := e.orderSvc.Checkout(ctx, cart, nextID("checkout"))
	if err != nil {
		t.Fatal(err)
	}
	e.trackOrder(order.OrderID)
	t.Cleanup(func() {
		if _, err := e.pool.Exec(ctx, "DELETE FROM exit_scan_attempts WHERE order_id=$1", order.OrderID); err != nil {
			t.Error(err)
		}
	})
	qr, err := e.paymentSvc.ProcessWebhook(ctx, service.WebhookPayload{OrderID: order.OrderID, Amount: order.TotalAmount, TransactionID: nextID("tx")})
	if err != nil {
		t.Fatal(err)
	}
	return &exitFixture{testEnv: e, api: exitRouter(e, maxItems, timeout), id: order.OrderID, qr: qr, barcode: code}
}

func exitRouter(e *testEnv, maxItems int, timeout time.Duration) http.Handler {
	svc := service.NewExitService(postgres.NewExitRepository(e.pool), e.txManager, service.ExitServiceConfig{
		StoreID: "STORE-INT", SigningSecret: e.exitSecret,
		QRTTL: 30 * time.Minute, ScanMaxDuration: 2 * time.Minute,
		MaxScanItems: maxItems, TxTimeout: timeout,
	})
	return handler.NewRouter(handler.NewCartHandler(e.cartSvc), handler.NewOrderHandler(e.orderSvc), handler.NewWebhookHandler(e.paymentSvc), handler.WithExitSimulator(handler.NewExitHandler(svc)))
}

func (f *exitFixture) key() string {
	var id string
	if err := f.pool.QueryRow(context.Background(), "SELECT gen_random_uuid()::text").Scan(&id); err != nil {
		f.t.Fatal(err)
	}
	return id
}

func requestExit(api http.Handler, path, key string, body any) *httptest.ResponseRecorder {
	method := http.MethodPost
	if body == nil {
		method = http.MethodGet
	}
	data, err := json.Marshal(body)
	if err != nil {
		panic(err)
	}
	req := httptest.NewRequest(method, path, bytes.NewReader(data))
	if key != "" {
		req.Header.Set("Idempotency-Key", key)
	}
	rec := httptest.NewRecorder()
	api.ServeHTTP(rec, req)
	return rec
}

func checkExit(t *testing.T, rec *httptest.ResponseRecorder, status int, code string) {
	t.Helper()
	var msg struct {
		Error string
		At    *time.Time `json:"confirmed_at"`
	}
	if rec.Code != status || json.Unmarshal(rec.Body.Bytes(), &msg) != nil || msg.Error != code || (msg.At != nil) != (code == "EXIT_ALREADY_CONFIRMED") {
		t.Fatalf("expected %d %s, got %d %s", status, code, rec.Code, msg.Error)
	}
}

func (f *exitFixture) start(key string) string {
	f.t.Helper()
	rec := requestExit(f.api, exitPath+"verify", key, map[string]string{"action": "start", "exit_qr_payload": f.qr})
	checkExit(f.t, rec, 200, "")
	var result domain.ScanStart
	if json.Unmarshal(rec.Body.Bytes(), &result) != nil || result.Token == "" || result.FinishBy.IsZero() {
		f.t.Fatal("missing scan credentials")
	}
	return result.Token
}

func (f *exitFixture) finish(key, token string, codes ...string) *httptest.ResponseRecorder {
	return requestExit(f.api, exitPath+"verify", key, map[string]any{"action": "finish", "scan_token": token, "scanned_barcodes": codes})
}
func (f *exitFixture) preview(qr string) *httptest.ResponseRecorder {
	return requestExit(f.api, exitPath+"preview", "", map[string]string{"exit_qr_payload": qr})
}

func TestPostgres_ExitProductsNoActiveItems(t *testing.T) {
	// Keep the fixture and the HTTP request on the same session-local catalog.
	cfg := openTestPool(t).Config()
	cfg.MinConns, cfg.MaxConns = 1, 1
	pool, err := pgxpool.NewWithConfig(context.Background(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	if _, err := pool.Exec(context.Background(), "CREATE TEMP TABLE products (LIKE public.products INCLUDING DEFAULTS)"); err != nil {
		t.Fatal(err)
	}
	e := newTestEnv(t, pool)
	e.insertProduct(100, 10, false)
	api := exitRouter(e, 500, 3*time.Second)
	rec := requestExit(api, exitPath+"products", "", nil)
	checkExit(t, rec, http.StatusOK, "")
	var catalog struct{ Items []domain.ExitProduct }
	if err := json.Unmarshal(rec.Body.Bytes(), &catalog); err != nil {
		t.Fatal(err)
	}
	if catalog.Items == nil || len(catalog.Items) != 0 {
		t.Fatalf("expected an empty items array, got %s", rec.Body)
	}
}

func TestPostgres_ExitRescanAndReplay(t *testing.T) {
	f := setupExit(t)
	ctx := context.Background()
	other := f.insertProduct(90, 3, true)
	if _, err := f.pool.Exec(ctx, "UPDATE products SET is_active=false,name='renamed' WHERE barcode=$1", f.barcode); err != nil {
		t.Fatal(err)
	}
	catalog := requestExit(f.api, exitPath+"products", "", nil)
	checkExit(t, catalog, 200, "")
	var products struct{ Items []domain.ExitProduct }
	if err := json.Unmarshal(catalog.Body.Bytes(), &products); err != nil {
		t.Fatal(err)
	}
	found := false
	for _, item := range products.Items {
		if item.Barcode == f.barcode {
			t.Fatal("inactive product in catalog")
		}
		if item.Barcode == other {
			found = true
		}
	}
	if !found {
		t.Fatal("missing active product")
	}
	preview := f.preview(f.qr)
	checkExit(t, preview, 200, "")
	if strings.Contains(preview.Body.String(), f.barcode) {
		t.Fatal("preview leaked paid items")
	}
	key := f.key()
	token := f.start(key)
	var count int
	if err := f.pool.QueryRow(ctx, "SELECT count(*) FROM exit_scan_attempts WHERE order_id=$1", f.id).Scan(&count); err != nil || count != 0 {
		t.Fatal("preview or start wrote an attempt")
	}
	bad := f.finish(key, token, f.barcode, other, "000unknown")
	checkExit(t, bad, 201, "")
	var a domain.ExitAttempt
	if err := json.Unmarshal(bad.Body.Bytes(), &a); err != nil || a.Result != "MISMATCH" || len(a.Comparison) != 3 {
		t.Fatalf("unexpected mismatch: %s", bad.Body)
	}
	for _, row := range a.Comparison {
		switch row.Barcode {
		case f.barcode:
			if row.Status != "MISSING" || row.Delta != -1 || row.ProductName == nil || *row.ProductName != "Test Product "+f.barcode {
				t.Fatal("lost snapshot")
			}
		case other:
			if row.Status != "UNEXPECTED" || row.ProductName == nil {
				t.Fatal("catalog name missing")
			}
		case "000unknown":
			if row.ProductName != nil || row.Status != "UNEXPECTED" {
				t.Fatal("unknown barcode lost")
			}
		default:
			t.Fatal("unexpected item")
		}
	}
	checkExit(t, f.finish(key, token, other, f.barcode, "000unknown"), 409, "IDEMPOTENCY_CONFLICT")
	next := f.key()
	newToken := f.start(next)
	good := f.finish(next, newToken, f.barcode, " "+f.barcode+" ")
	checkExit(t, good, 201, "")
	var match domain.ExitAttempt
	if err := json.Unmarshal(good.Body.Bytes(), &match); err != nil || match.Result != "MATCH" || match.ID == "" || match.OrderID != f.id {
		t.Fatal("expected MATCH")
	}
	checkExit(t, f.preview(f.qr), 409, "EXIT_ALREADY_CONFIRMED")
	replay := f.finish(next, newToken, f.barcode, f.barcode)
	checkExit(t, replay, 200, "")
	if replay.Body.String() != good.Body.String() {
		t.Fatal("MATCH replay changed")
	}
	prior := f.finish(key, token, f.barcode, other, "000unknown")
	checkExit(t, prior, 200, "")
	if prior.Body.String() != bad.Body.String() {
		t.Fatal("MISMATCH replay changed")
	}
	var stock, payments int
	var status string
	err := f.pool.QueryRow(ctx, `SELECT (SELECT stock FROM products WHERE barcode=$2),status,
 (SELECT count(*) FROM payment_transactions WHERE order_id=$1),
 (SELECT count(*) FROM exit_scan_attempts WHERE order_id=$1) FROM orders WHERE id=$1`, f.id, f.barcode).Scan(&stock, &status, &payments, &count)
	if err != nil || stock != 8 || status != "PAID" || payments != 1 || count != 2 {
		t.Fatalf("unexpected state %v %d %s %d %d", err, stock, status, payments, count)
	}
}

func TestPostgres_ExitValidation(t *testing.T) {
	f := setupExit(t)
	ctx := context.Background()
	checkExit(t, f.preview(f.qr+"x"), 422, "INVALID_EXIT_QR")
	checkExit(t, f.preview(exitqr.GenerateExitToken(f.id, time.Unix(0, 0), f.exitSecret)), 422, "INVALID_EXIT_QR")
	key := f.key()
	for _, invalid := range []string{"", "malformed"} {
		checkExit(t, requestExit(f.api, exitPath+"verify", invalid, map[string]string{"action": "start", "exit_qr_payload": f.qr}), 400, "INVALID_REQUEST")
	}
	token := f.start(key)
	checkExit(t, f.finish(f.key(), token, f.barcode), 400, "INVALID_REQUEST")
	checkExit(t, f.finish(key, token+"x", f.barcode), 400, "INVALID_REQUEST")
	checkExit(t, f.finish(key, token, " "), 400, "INVALID_REQUEST")
	checkExit(t, f.finish(key, token), 400, "INVALID_REQUEST")
	cart := f.createCartWithItem(f.barcode, 1)
	pending, err := f.orderSvc.Checkout(ctx, cart, nextID("checkout"))
	if err != nil {
		t.Fatal(err)
	}
	f.trackOrder(pending.OrderID)
	checkExit(t, f.preview(exitqr.GenerateExitToken(pending.OrderID, time.Now(), f.exitSecret)), 422, "ORDER_NOT_PAID")
	if _, err := f.pool.Exec(ctx, "UPDATE carts SET store_id=$2 WHERE id=(SELECT cart_id FROM orders WHERE id=$1)", f.id, nextID("s")); err != nil {
		t.Fatal(err)
	}
	checkExit(t, f.preview(f.qr), 403, "STORE_MISMATCH")
	checkExit(t, f.finish(key, token, f.barcode), 403, "STORE_MISMATCH")
}

func TestPostgres_ExitDeadlines(t *testing.T) {
	f := setupExit(t)
	ctx := context.Background()
	// Use the DB clock for a scan that began before the receipt expired.
	var paid time.Time
	err := f.pool.QueryRow(ctx, "UPDATE orders SET paid_at=clock_timestamp()-interval '31 minutes' WHERE id=$1 RETURNING paid_at", f.id).Scan(&paid)
	if err != nil {
		t.Fatal(err)
	}
	qr := exitqr.GenerateExitToken(f.id, paid, f.exitSecret)
	checkExit(t, f.preview(qr), 410, "EXIT_QR_EXPIRED")
	checkExit(t, requestExit(f.api, exitPath+"verify", f.key(), map[string]string{"action": "start", "exit_qr_payload": qr}), 410, "EXIT_QR_EXPIRED")
	sign := func(key string, end time.Time) string {
		token, err := exitqr.SignScanToken(exitqr.ScanClaims{OrderID: f.id, StoreID: "STORE-INT", Key: key, StartedAt: paid.Add(29 * time.Minute), FinishBy: end}, f.exitSecret)
		if err != nil {
			t.Fatal(err)
		}
		return token
	}
	late := f.key()
	checkExit(t, f.finish(late, sign(late, paid.Add(30*time.Minute)), f.barcode), 410, "SCAN_DEADLINE_EXCEEDED")
	key := f.key()
	token := sign(key, paid.Add(32*time.Minute))
	checkExit(t, f.finish(key, token, f.barcode, f.barcode), 201, "")
	checkExit(t, f.finish(key, token, f.barcode, f.barcode), 200, "")
}

type timedExitRepository struct {
	domain.ExitRepository
	countedAt time.Time
}

func (r *timedExitRepository) PaidUnitCount(ctx context.Context, id string) (int, error) {
	count, err := r.ExitRepository.PaidUnitCount(ctx, id)
	if err != nil {
		return 0, err
	}
	// Use the same database clock as Start, without sleeping or locking order_items.
	r.countedAt, _, err = r.ExitRepository.ExitState(ctx, id)
	return count, err
}

func TestPostgres_ExitStartAfterScanLimitLookup(t *testing.T) {
	f := setupExit(t)
	repo := &timedExitRepository{ExitRepository: postgres.NewExitRepository(f.pool)}
	const window = 2 * time.Second
	svc := service.NewExitService(repo, f.txManager, service.ExitServiceConfig{
		StoreID: "STORE-INT", SigningSecret: f.exitSecret, QRTTL: 30 * time.Minute,
		ScanMaxDuration: window, MaxScanItems: 1, TxTimeout: 3 * time.Second,
	})
	start, err := svc.Start(context.Background(), f.key(), f.qr)
	if err != nil {
		t.Fatal(err)
	}
	claims, err := exitqr.VerifyScanToken(start.Token, f.exitSecret)
	if err != nil {
		t.Fatal(err)
	}
	if repo.countedAt.IsZero() || claims.StartedAt.Before(repo.countedAt) {
		t.Fatalf("scan started at %v before limit lookup completed at %v", claims.StartedAt, repo.countedAt)
	}
	if !start.FinishBy.Equal(claims.StartedAt.Add(window)) || !claims.FinishBy.Equal(start.FinishBy) {
		t.Fatal("scan must receive the full window in both response and token")
	}
}

func TestPostgres_ExitClockHeaders(t *testing.T) {
	f := setupExit(t)
	db := postgres.NewExitRepository(f.pool)
	databaseTime := func() time.Time {
		t.Helper()
		now, _, err := db.ExitState(context.Background(), f.id)
		if err != nil {
			t.Fatal(err)
		}
		return now
	}
	before := databaseTime()
	preview := f.preview(f.qr)
	checkExit(t, preview, http.StatusOK, "")
	var body map[string]any
	if err := json.Unmarshal(preview.Body.Bytes(), &body); err != nil || len(body) != 2 || body["order_id"] != f.id || body["exit_expires_at"] == nil {
		t.Fatal("preview must keep the existing two-field JSON contract")
	}
	head := httptest.NewRecorder()
	f.api.ServeHTTP(head, httptest.NewRequest(http.MethodHead, exitPath+"products", nil))
	if head.Code != http.StatusOK || head.Body.Len() != 0 {
		t.Fatalf("clock probe: status %d, body %d bytes", head.Code, head.Body.Len())
	}
	after := databaseTime()
	const header = "X-Exit-Server-Time"
	for _, rec := range []*httptest.ResponseRecorder{preview, head} {
		h := rec.Header()
		if h.Get("Cache-Control") != "no-store" || !slices.Contains(h.Values("Access-Control-Expose-Headers"), header) {
			t.Fatalf("missing fresh browser-visible clock: %v", h)
		}
		at, err := time.Parse(time.RFC3339Nano, h.Get(header))
		if err != nil || at.Before(before) || at.After(after) {
			t.Fatalf("invalid database clock sample %q", h.Get(header))
		}
		before = at
	}
}

func TestPostgres_ExitScanLimit(t *testing.T) {
	f := setupExitWithLimits(t, 3, 3*time.Second)
	checkLimit := func(rec *httptest.ResponseRecorder, want string) {
		t.Helper()
		const header = "X-Exit-Max-Scan-Items"
		if rec.Header().Get(header) != want || !slices.Contains(rec.Header().Values("Access-Control-Expose-Headers"), header) {
			t.Fatalf("expected browser-visible scan limit %s, got %v", want, rec.Header())
		}
	}
	checkLimit(f.preview(f.qr), "3")
	// The two paid units must remain scannable even after reducing the limit.
	f.api = exitRouter(f.testEnv, 1, 3*time.Second)
	checkLimit(f.preview(f.qr), "2")
	key := f.key()
	start := requestExit(f.api, exitPath+"verify", key, map[string]string{"action": "start", "exit_qr_payload": f.qr})
	checkExit(t, start, 200, "")
	checkLimit(start, "2")
	var scan domain.ScanStart
	if err := json.Unmarshal(start.Body.Bytes(), &scan); err != nil {
		t.Fatal(err)
	}
	const startedHeader = "X-Exit-Scan-Started-At"
	if !slices.Contains(start.Header().Values("Access-Control-Expose-Headers"), startedHeader) {
		t.Fatal("scan start time is not visible to the browser")
	}
	claims, err := exitqr.VerifyScanToken(scan.Token, f.exitSecret)
	if err != nil {
		t.Fatal(err)
	}
	started, err := time.Parse(time.RFC3339Nano, start.Header().Get(startedHeader))
	if err != nil || !started.Equal(claims.StartedAt) || !scan.FinishBy.Equal(claims.FinishBy) {
		t.Fatal("browser scan window differs from the signed window")
	}
	over := f.finish(key, scan.Token, f.barcode, f.barcode, f.barcode)
	checkExit(t, over, 400, "INVALID_REQUEST")
	checkLimit(over, "2")
	checkExit(t, f.finish(key, scan.Token, f.barcode, f.barcode), 201, "")
}

func TestPostgres_ExitTimeoutAndRetry(t *testing.T) {
	f := setupExitWithLimits(t, 2, 250*time.Millisecond)
	key := f.key()
	token := f.start(key)
	ctx := context.Background()
	tx, err := f.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, "SELECT id FROM orders WHERE id=$1 FOR UPDATE", f.id); err != nil {
		t.Fatal(err)
	}
	done := make(chan *httptest.ResponseRecorder, 1)
	go func() { done <- f.finish(key, token, f.barcode, f.barcode) }()
	select {
	case rec := <-done:
		checkExit(t, rec, 503, "SERVICE_UNAVAILABLE")
	case <-time.After(2 * time.Second):
		t.Fatal("finish did not respect transaction timeout")
	}
	if err := tx.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	checkExit(t, f.finish(key, token, f.barcode, f.barcode), 201, "")
	checkExit(t, f.finish(key, token, f.barcode, f.barcode), 200, "")
}

func TestPostgres_ExitDeadlineAfterLockWait(t *testing.T) {
	f := setupExit(t)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	first, second := f.key(), f.key()
	var now time.Time
	if err := f.pool.QueryRow(ctx, "SELECT clock_timestamp()").Scan(&now); err != nil {
		t.Fatal(err)
	}
	deadline := now.Add(time.Second)
	sign := func(key string) string {
		token, err := exitqr.SignScanToken(exitqr.ScanClaims{
			OrderID: f.id, StoreID: "STORE-INT", Key: key, StartedAt: now, FinishBy: deadline,
		}, f.exitSecret)
		if err != nil {
			t.Fatal(err)
		}
		return token
	}
	original, waiting := sign(first), sign(second)
	checkExit(t, f.finish(first, original, f.barcode), 201, "")
	tx, err := f.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(context.Background())
	if _, err := tx.Exec(ctx, "SELECT id FROM orders WHERE id=$1 FOR UPDATE", f.id); err != nil {
		t.Fatal(err)
	}
	done := make(chan *httptest.ResponseRecorder, 1)
	go func() { done <- f.finish(second, waiting, f.barcode, f.barcode) }()
	// Wait on PostgreSQL's clock, so the deadline passes while the order is locked.
	if _, err := tx.Exec(ctx, "SELECT pg_sleep_until($1)", deadline); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	select {
	case response := <-done:
		checkExit(t, response, 410, "SCAN_DEADLINE_EXCEEDED")
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	checkExit(t, f.finish(first, original, f.barcode), 200, "")
}

func TestPostgres_ExitConcurrentFinish(t *testing.T) {
	for _, same := range []bool{false, true} {
		t.Run(fmt.Sprintf("same_key_%t", same), func(t *testing.T) {
			f := setupExit(t)
			const n = 6
			var workers sync.WaitGroup
			start := make(chan struct{})
			results := make(chan *httptest.ResponseRecorder, n)
			key := f.key()
			token := f.start(key)
			for i := 0; i < n; i++ {
				if !same && i > 0 {
					key = f.key()
					token = f.start(key)
				}
				workers.Add(1)
				go func(k, s string) {
					defer workers.Done()
					<-start
					results <- f.finish(k, s, f.barcode, f.barcode)
				}(key, token)
			}
			close(start)
			workers.Wait()
			close(results)
			created := 0
			var original string
			for rec := range results {
				if rec.Code == 201 {
					created++
				} else if same {
					checkExit(t, rec, 200, "")
				} else {
					checkExit(t, rec, 409, "EXIT_ALREADY_CONFIRMED")
					continue
				}
				if original != "" && original != rec.Body.String() {
					t.Fatal("replay response differs")
				}
				original = rec.Body.String()
			}
			if created != 1 {
				t.Fatalf("created %d attempts", created)
			}
		})
	}
}

func (f *exitFixture) rescan(token string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodHead, exitPath+"verify", nil)
	req.Header.Set("Authorization", "Bearer "+token)
	rec := httptest.NewRecorder()
	f.api.ServeHTTP(rec, req)
	return rec
}

func TestPostgres_ExitRescanChecksCurrentOrder(t *testing.T) {
	f := setupExit(t)
	if rec := f.rescan(""); rec.Code != http.StatusBadRequest {
		t.Fatal("missing scan token accepted")
	}
	key := f.key()
	token := f.start(key)
	mismatch := f.finish(key, token, f.barcode)
	checkExit(t, mismatch, 201, "")
	if !strings.Contains(mismatch.Header().Get("Allow"), "HEAD") {
		t.Fatal("missing status capability")
	}
	rec := f.rescan(token)
	if rec.Code != 200 || rec.Body.Len() != 0 || rec.Header().Get("Cache-Control") != "no-store" {
		t.Fatal("missing fresh eligibility check")
	}
	if _, err := time.Parse(time.RFC3339Nano, rec.Header().Get("X-Exit-Server-Time")); err != nil {
		t.Fatal(err)
	}
	winner := f.key()
	checkExit(t, f.finish(winner, f.start(winner), f.barcode, f.barcode), 201, "")
	// Returning the immutable finish result does not authorize another scan.
	replay := f.finish(key, token, f.barcode)
	checkExit(t, replay, http.StatusOK, "")
	if replay.Body.String() != mismatch.Body.String() || !strings.Contains(replay.Header().Get("Allow"), "HEAD") {
		t.Fatal("a replay must preserve the same mismatch and allow a fresh status check")
	}
	rec = f.rescan(token)
	if rec.Code != 409 || rec.Header().Get("X-Exit-Error") != "EXIT_ALREADY_CONFIRMED" || rec.Body.Len() != 0 {
		t.Fatal("another tab already confirmed the receipt")
	}
	var count int
	if err := f.pool.QueryRow(context.Background(), "SELECT count(*) FROM exit_scan_attempts WHERE order_id=$1", f.id).Scan(&count); err != nil || count != 2 {
		t.Fatal("rescan wrote an attempt")
	}
}

func TestPostgres_ExitRescanExpired(t *testing.T) {
	f := setupExit(t)
	key := f.key()
	token := f.start(key)
	checkExit(t, f.finish(key, token, f.barcode), 201, "")
	if _, err := f.pool.Exec(context.Background(), "UPDATE orders SET paid_at=clock_timestamp()-interval '31 minutes' WHERE id=$1", f.id); err != nil {
		t.Fatal(err)
	}
	if rec := f.rescan(token); rec.Code != 410 || rec.Header().Get("X-Exit-Error") != "EXIT_QR_EXPIRED" {
		t.Fatal("rescan allowed after expiry")
	}
}
