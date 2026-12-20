package tests_test

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"regexp"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/require"
)

const testStoreID = "STORE-HCMUS-01"

// DTOs matching docs/ssc-phase1.md and confirmed Role 2 Backend payloads.

type CreateCartRequest struct {
	StoreID string `json:"store_id"`
}

type AddItemRequest struct {
	Barcode  string `json:"barcode"`
	Quantity int    `json:"quantity"`
}

type UpdateQtyRequest struct {
	Quantity int `json:"quantity"`
}

type CartItem struct {
	CartID    string `json:"cart_id,omitempty"`
	Barcode   string `json:"barcode"`
	Name      string `json:"name"`
	UnitPrice int    `json:"unit_price"`
	Quantity  int    `json:"quantity"`
	Subtotal  int    `json:"subtotal"`
	ImageURL  string `json:"image_url,omitempty"`
}

type CartResponse struct {
	CartID      string     `json:"cart_id"`
	StoreID     string     `json:"store_id"`
	Status      string     `json:"status"`
	Items       []CartItem `json:"items"`
	TotalAmount int        `json:"total_amount"`
}

type CheckoutRequest struct {
	CartID string `json:"cart_id"`
}

type VietQRInfo struct {
	QRURL    string `json:"qr_url"`
	DeepLink string `json:"deep_link"`
}

type CheckoutResponse struct {
	OrderID     string     `json:"order_id"`
	Status      string     `json:"status"`
	TotalAmount int        `json:"total_amount"`
	VietQR      VietQRInfo `json:"vietqr"`
	ExpiresAt   time.Time  `json:"expires_at"`
}

type ReceiptInfo struct {
	ExitQRPayload string `json:"exit_qr_payload"`
}

type OrderStatusResponse struct {
	OrderID string       `json:"order_id"`
	Status  string       `json:"status"`
	Receipt *ReceiptInfo `json:"receipt,omitempty"`
}

type SimulatePayRequest struct {
	Provider string `json:"provider"`
}

type WebhookPaymentRequest struct {
	OrderID       string `json:"order_id"`
	Amount        int    `json:"amount"`
	TransactionID string `json:"transaction_id"`
}

type ErrorResponse struct {
	Error string `json:"error"`
}

// Phase 2 DTOs matching docs/ssc-phase2.md Section 3.

type ExitProductItem struct {
	Barcode string `json:"barcode"`
	Name    string `json:"name"`
}

type ExitProductsResponse struct {
	Items []ExitProductItem `json:"items"`
}

type ExitPreviewRequest struct {
	ExitQRPayload string `json:"exit_qr_payload"`
}

type ExitPreviewResponse struct {
	OrderID       string    `json:"order_id"`
	ExitExpiresAt time.Time `json:"exit_expires_at"`
}

type ExitVerifyStartRequest struct {
	Action        string `json:"action"`
	ExitQRPayload string `json:"exit_qr_payload"`
}

type ExitVerifyStartResponse struct {
	ScanToken string    `json:"scan_token"`
	FinishBy  time.Time `json:"finish_by"`
}

type ExitVerifyFinishRequest struct {
	Action          string   `json:"action"`
	ScanToken       string   `json:"scan_token"`
	ScannedBarcodes []string `json:"scanned_barcodes"`
}

type ExitComparisonRow struct {
	Barcode     string  `json:"barcode"`
	ProductName *string `json:"product_name"`
	Expected    int     `json:"expected"`
	Scanned     int     `json:"scanned"`
	Delta       int     `json:"delta"`
	Status      string  `json:"status"`
}

type ExitVerifyFinishResponse struct {
	AttemptID  string              `json:"attempt_id"`
	OrderID    string              `json:"order_id"`
	CheckedAt  time.Time           `json:"checked_at"`
	Result     string              `json:"result"`
	Comparison []ExitComparisonRow `json:"comparison"`
}

type ExitErrorResponse struct {
	Error       string     `json:"error"`
	ConfirmedAt *time.Time `json:"confirmed_at,omitempty"`
}

// TestEnv holds HTTP and optional PostgreSQL connections for black-box Phase 1 tests.
type TestEnv struct {
	BaseURL string
	Client  *http.Client
	DB      *pgxpool.Pool
	IsLive  bool
}

// newContractEnv targets TEST_API_URL if set, or boots an ephemeral in-memory contract stub.
// When QA_REQUIRE_LIVE=1, it refuses to fall back to the stub so CI enforces live backend checks.
// When both TEST_API_URL and DATABASE_URL are set, it also attaches DB and resets seed state.
func newContractEnv(t *testing.T) *TestEnv {
	t.Helper()

	apiURL := strings.TrimRight(strings.TrimSpace(os.Getenv("TEST_API_URL")), "/")
	dbURL := strings.TrimSpace(os.Getenv("DATABASE_URL"))

	if os.Getenv("QA_REQUIRE_LIVE") == "1" && (apiURL == "" || dbURL == "") {
		t.Fatalf("QA_REQUIRE_LIVE=1 requires both TEST_API_URL and DATABASE_URL")
	}

	if apiURL == "" {
		// Isolated contract mode: generate ephemeral runtime secrets if not already in env.
		if os.Getenv("WEBHOOK_HMAC_SECRET") == "" && os.Getenv("HMAC_SECRET") == "" {
			t.Setenv("WEBHOOK_HMAC_SECRET", randomHex(t, 32))
		}
		if os.Getenv("EXIT_QR_SIGNING_SECRET") == "" {
			t.Setenv("EXIT_QR_SIGNING_SECRET", randomHex(t, 32))
		}
		srv := newContractStubServer(t)
		t.Cleanup(srv.Close)
		return &TestEnv{
			BaseURL: srv.URL + "/api/v1",
			Client:  &http.Client{Timeout: 10 * time.Second},
			IsLive:  false,
		}
	}

	env := &TestEnv{
		BaseURL: apiURL,
		Client:  &http.Client{Timeout: 10 * time.Second},
		IsLive:  true,
	}
	if dbURL != "" {
		env.DB = connectAndResetDB(t, dbURL)
	}
	return env
}

// newLiveEnv requires BOTH TEST_API_URL and DATABASE_URL so DB-invariant assertions
// never silently pass against an in-memory stub.
func newLiveEnv(t *testing.T) *TestEnv {
	t.Helper()

	apiURL := strings.TrimRight(strings.TrimSpace(os.Getenv("TEST_API_URL")), "/")
	dbURL := strings.TrimSpace(os.Getenv("DATABASE_URL"))

	if apiURL == "" || dbURL == "" {
		if os.Getenv("QA_REQUIRE_LIVE") == "1" {
			t.Fatalf("QA_REQUIRE_LIVE=1 requires both TEST_API_URL and DATABASE_URL")
		}
		t.Skip("requires live backend + PostgreSQL (set TEST_API_URL and DATABASE_URL)")
	}

	pool := connectAndResetDB(t, dbURL)
	return &TestEnv{
		BaseURL: apiURL,
		Client:  &http.Client{Timeout: 10 * time.Second},
		DB:      pool,
		IsLive:  true,
	}
}

func connectAndResetDB(t *testing.T, dbURL string) *pgxpool.Pool {
	t.Helper()

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	pool, err := pgxpool.New(ctx, dbURL)
	require.NoError(t, err, "connect PostgreSQL pool")
	require.NoError(t, pool.Ping(ctx), "ping PostgreSQL")

	resetDatabase(t, pool)
	t.Cleanup(func() {
		// Restore pristine seed values and tables even if a test mutates products and fails early.
		resetDatabase(t, pool)
		pool.Close()
	})
	return pool
}

// resetDatabase truncates transactional tables and restores the exact 5 seed products
// from infra/migrations/002_seed.sql using ON CONFLICT DO UPDATE (since 002_seed.sql uses DO NOTHING).
func resetDatabase(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	tx, err := pool.Begin(ctx)
	require.NoError(t, err, "begin DB reset tx")
	defer func() {
		_ = tx.Rollback(ctx)
	}()

	_, err = tx.Exec(ctx, `
		DO $$
		BEGIN
			IF to_regclass('public.exit_scan_attempts') IS NOT NULL THEN
				TRUNCATE TABLE exit_scan_attempts;
			END IF;
		END $$;
	`)
	require.NoError(t, err, "truncate exit_scan_attempts if present")

	_, err = tx.Exec(ctx, `
		TRUNCATE TABLE payment_transactions, order_items, orders, cart_items, carts RESTART IDENTITY CASCADE
	`)
	require.NoError(t, err, "truncate transactional tables")

	_, err = tx.Exec(ctx, `
		INSERT INTO products (barcode, name, price, stock, image_url, is_active) VALUES
			('89345601', 'Coca-Cola Can 330ml',               10000, 50,  'https://placehold.co/300x300?text=Coca-Cola', TRUE),
			('89345602', 'Aquafina Water 500ml',              5000,  100, 'https://placehold.co/300x300?text=Aquafina',  TRUE),
			('89345603', 'Oishi Crab Snack 40g',              7000,  40,  'https://placehold.co/300x300?text=Oishi',     TRUE),
			('89345604', 'Milo UHT Milk 180ml',               8000,  60,  'https://placehold.co/300x300?text=Milo',      TRUE),
			('89345605', 'Hao Hao Noodles 75g',               4500,  120, 'https://placehold.co/300x300?text=HaoHao',    TRUE),
			('8934588012112', 'Trà Xanh Không Độ 455ml',      10000, 100, 'https://example.com/tra-xanh.jpg',          TRUE),
			('8935001701111', 'Nước Ngọt Coca Cola 320ml',    11000, 150, 'https://example.com/coca.jpg',              TRUE),
			('8934563138164', 'Snack Khoai Tây O''Star Kim Chi 63g', 15000, 80, 'https://example.com/ostar.jpg',       TRUE),
			('8934563188169', 'Mì Hảo Hảo Tôm Chua Cay 75g',  4500,  200, 'https://example.com/hao-hao.jpg',           TRUE),
			('8936036010021', 'Nước Khoáng Lavie 500ml',      6000,  120, 'https://example.com/lavie.jpg',             TRUE)
		ON CONFLICT (barcode) DO UPDATE SET
			name      = EXCLUDED.name,
			price     = EXCLUDED.price,
			stock     = EXCLUDED.stock,
			image_url = EXCLUDED.image_url,
			is_active = EXCLUDED.is_active
	`)
	require.NoError(t, err, "restore seed products")

	_, err = tx.Exec(ctx, `
		DELETE FROM products WHERE barcode NOT IN (
			'89345601', '89345602', '89345603', '89345604', '89345605',
			'8934588012112', '8935001701111', '8934563138164', '8934563188169', '8936036010021'
		)
	`)
	require.NoError(t, err, "remove non-seed products")

	require.NoError(t, tx.Commit(ctx), "commit DB reset tx")
}

// doJSON sends an HTTP request with optional JSON body and headers, returning the response and raw bytes.
func (e *TestEnv) doJSON(t *testing.T, method, path string, body any, headers map[string]string) (*http.Response, []byte) {
	t.Helper()

	var raw []byte
	if body != nil {
		switch v := body.(type) {
		case []byte:
			raw = v
		default:
			var err error
			raw, err = json.Marshal(v)
			require.NoError(t, err)
		}
	}

	req, err := http.NewRequest(method, e.BaseURL+path, bytes.NewReader(raw))
	require.NoError(t, err)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}

	resp, err := e.Client.Do(req)
	require.NoError(t, err)
	defer resp.Body.Close()

	respBytes, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	return resp, respBytes
}

// doRaw performs a raw HTTP call without requiring *testing.T fatal calls inside goroutines.
func (e *TestEnv) doRaw(method, path string, rawBody []byte, headers map[string]string) (int, []byte, error) {
	req, err := http.NewRequest(method, e.BaseURL+path, bytes.NewReader(rawBody))
	if err != nil {
		return 0, nil, err
	}
	if len(rawBody) > 0 {
		req.Header.Set("Content-Type", "application/json")
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}

	resp, err := e.Client.Do(req)
	if err != nil {
		return 0, nil, err
	}
	defer resp.Body.Close()

	respBytes, err := io.ReadAll(resp.Body)
	return resp.StatusCode, respBytes, err
}

func configuredStoreID() string {
	if s := strings.TrimSpace(os.Getenv("STORE_ID")); s != "" {
		return s
	}
	return testStoreID
}

func (e *TestEnv) createCart(t *testing.T) CartResponse {
	t.Helper()
	return e.createCartForStore(t, configuredStoreID())
}

func (e *TestEnv) createCartForStore(t *testing.T, storeID string) CartResponse {
	t.Helper()
	resp, raw := e.doJSON(t, http.MethodPost, "/carts", CreateCartRequest{StoreID: storeID}, nil)
	require.Equal(t, http.StatusCreated, resp.StatusCode, "createCart body: %s", string(raw))

	var out CartResponse
	require.NoError(t, json.Unmarshal(raw, &out))
	return out
}

func (e *TestEnv) addItem(t *testing.T, cartID, barcode string, qty int) CartResponse {
	t.Helper()
	resp, raw := e.doJSON(t, http.MethodPost, "/carts/"+cartID+"/items", AddItemRequest{
		Barcode:  barcode,
		Quantity: qty,
	}, nil)
	require.Equal(t, http.StatusOK, resp.StatusCode, "addItem body: %s", string(raw))

	var out CartResponse
	require.NoError(t, json.Unmarshal(raw, &out))
	return out
}

func (e *TestEnv) checkout(t *testing.T, cartID, idempotencyKey string) (*http.Response, []byte, CheckoutResponse) {
	t.Helper()
	headers := map[string]string{}
	if idempotencyKey != "" {
		headers["Idempotency-Key"] = idempotencyKey
	}
	resp, raw := e.doJSON(t, http.MethodPost, "/orders/checkout", CheckoutRequest{CartID: cartID}, headers)
	var out CheckoutResponse
	_ = json.Unmarshal(raw, &out)
	return resp, raw, out
}

func (e *TestEnv) getOrderStatus(t *testing.T, orderID string) (*http.Response, []byte, OrderStatusResponse) {
	t.Helper()
	resp, raw := e.doJSON(t, http.MethodGet, "/orders/"+orderID+"/status", nil, nil)
	var out OrderStatusResponse
	_ = json.Unmarshal(raw, &out)
	return resp, raw, out
}

// webhookSecret mirrors backend config lookup: WEBHOOK_HMAC_SECRET -> HMAC_SECRET.
func webhookSecret(t *testing.T) string {
	t.Helper()
	for _, k := range []string{"WEBHOOK_HMAC_SECRET", "HMAC_SECRET"} {
		if v := os.Getenv(k); v != "" {
			return v
		}
	}
	t.Fatalf("no webhook HMAC secret in env (set WEBHOOK_HMAC_SECRET or HMAC_SECRET)")
	return ""
}

func signWebhookRaw(rawBody []byte, secret string) string {
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write(rawBody)
	return hex.EncodeToString(mac.Sum(nil))
}

func signWebhook(t *testing.T, rawBody []byte) string {
	t.Helper()
	return signWebhookRaw(rawBody, webhookSecret(t))
}

// exitQRSecret mirrors backend config.go: EXIT_QR_SIGNING_SECRET -> WEBHOOK_HMAC_SECRET -> HMAC_SECRET.
// Trap 3: Secret fallback order must mirror config.go, or CI fails when only WEBHOOK_HMAC_SECRET is set.
func exitQRSecret(t *testing.T) string {
	t.Helper()
	for _, k := range []string{"EXIT_QR_SIGNING_SECRET", "WEBHOOK_HMAC_SECRET", "HMAC_SECRET"} {
		if v := os.Getenv(k); v != "" {
			return v
		}
	}
	t.Fatalf("no exit-QR signing secret in env (set EXIT_QR_SIGNING_SECRET, WEBHOOK_HMAC_SECRET, or HMAC_SECRET)")
	return ""
}

var sig16HexPattern = regexp.MustCompile(`^[0-9a-f]{16}$`)

// verifyExitQR verifies EXIT|<orderID>|<paidAt RFC3339 UTC>|<sig16> and returns paidAt.
func verifyExitQR(t *testing.T, token, wantOrderID string) time.Time {
	t.Helper()
	paidAt, err := verifyExitQRToken(token, wantOrderID, exitQRSecret(t))
	require.NoError(t, err)
	return paidAt
}

// verifyExitQRToken performs pure cryptographic and structural validation of an Exit QR token.
func verifyExitQRToken(token, wantOrderID, secret string) (time.Time, error) {
	parts := strings.Split(token, "|")
	if len(parts) != 4 {
		return time.Time{}, fmt.Errorf("want 4 pipe-separated parts (EXIT|orderID|paidAt|signature), got %d in %q", len(parts), token)
	}
	if parts[0] != "EXIT" {
		return time.Time{}, fmt.Errorf("expected prefix EXIT, got %q", parts[0])
	}
	if parts[1] != wantOrderID {
		return time.Time{}, fmt.Errorf("expected orderID %q, got %q", wantOrderID, parts[1])
	}

	// Trap 1: Re-sign parts[2] verbatim. If the backend ever uses RFC3339Nano, reformatting from
	// time.Time would change the MAC. time.Parse(time.RFC3339, ...) accepts fractional seconds, so
	// parsing is safe while signing the raw field preserves exact MAC compatibility.
	rawTS := parts[2]
	paidAt, err := time.Parse(time.RFC3339, rawTS)
	if err != nil {
		return time.Time{}, fmt.Errorf("paidAt must be RFC3339: %w", err)
	}
	if paidAt.Location() != time.UTC {
		return time.Time{}, fmt.Errorf("paidAt must be normalized to UTC, got %v", paidAt.Location())
	}

	if !sig16HexPattern.MatchString(parts[3]) {
		return time.Time{}, fmt.Errorf("signature %q must be 16 lowercase hex chars", parts[3])
	}

	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte("EXIT|" + wantOrderID + "|" + rawTS))
	want := hex.EncodeToString(mac.Sum(nil))[:16]

	// Trap 2: Constant-time compare with hmac.Equal, not ==.
	if !hmac.Equal([]byte(parts[3]), []byte(want)) {
		return time.Time{}, errors.New("exit QR signature mismatch")
	}
	return paidAt, nil
}

// extractExitQRPayload reads exit_qr_payload from either top-level (POST /webhooks/payment)
// or nested receipt.exit_qr_payload (GET /orders/{id}/status and POST /orders/{id}/pay).
func extractExitQRPayload(t *testing.T, rawBody []byte) string {
	t.Helper()
	var payload struct {
		ExitQRPayload string       `json:"exit_qr_payload"`
		Receipt       *ReceiptInfo `json:"receipt"`
	}
	require.NoError(t, json.Unmarshal(rawBody, &payload), "unmarshal exit_qr_payload response: %s", string(rawBody))
	if payload.ExitQRPayload != "" {
		return payload.ExitQRPayload
	}
	if payload.Receipt != nil && payload.Receipt.ExitQRPayload != "" {
		return payload.Receipt.ExitQRPayload
	}
	t.Fatalf("expected non-empty exit_qr_payload in response: %s", string(rawBody))
	return ""
}

// assertExitQRMatchesDBPaidAt asserts the Exit QR timestamp agrees with orders.paid_at in PostgreSQL.
func assertExitQRMatchesDBPaidAt(t *testing.T, db *pgxpool.Pool, orderID string, qrPaidAt time.Time) {
	t.Helper()
	if db == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	var dbPaidAt time.Time
	err := db.QueryRow(ctx, `SELECT paid_at FROM orders WHERE id = $1`, orderID).Scan(&dbPaidAt)
	require.NoError(t, err, "query orders.paid_at")
	require.WithinDuration(t, dbPaidAt.UTC().Truncate(time.Second), qrPaidAt, time.Second)
}

func randomHex(t *testing.T, numBytes int) string {
	t.Helper()
	buf := make([]byte, numBytes)
	_, err := rand.Read(buf)
	require.NoError(t, err)
	return hex.EncodeToString(buf)
}

func randomID(t *testing.T, prefix string) string {
	t.Helper()
	return prefix + "-" + randomHex(t, 6)
}

func newUUIDv4(t *testing.T) string {
	t.Helper()
	var b [16]byte
	_, err := rand.Read(b[:])
	require.NoError(t, err)
	b[6] = (b[6] & 0x0f) | 0x40
	b[8] = (b[8] & 0x3f) | 0x80
	return fmt.Sprintf("%08x-%04x-%04x-%04x-%012x",
		b[0:4], b[4:6], b[6:8], b[8:10], b[10:16])
}

func signExitQR(t *testing.T, orderID string, paidAt time.Time) string {
	t.Helper()
	secret := exitQRSecret(t)
	ts := paidAt.UTC().Format(time.RFC3339)
	unsigned := "EXIT|" + orderID + "|" + ts
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(unsigned))
	sig := hex.EncodeToString(mac.Sum(nil))[:16]
	return unsigned + "|" + sig
}

func (e *TestEnv) createPaidOrderForExit(t *testing.T, storeID string, items map[string]int) (string, string) {
	t.Helper()
	cart := e.createCartForStore(t, storeID)

	barcodes := make([]string, 0, len(items))
	for bc := range items {
		barcodes = append(barcodes, bc)
	}
	sort.Strings(barcodes)

	for _, bc := range barcodes {
		e.addItem(t, cart.CartID, bc, items[bc])
	}

	chkResp, chkRaw, out := e.checkout(t, cart.CartID, randomID(t, "exit-chk"))
	require.Equal(t, http.StatusCreated, chkResp.StatusCode, "checkout body: %s", string(chkRaw))

	whBody, err := json.Marshal(WebhookPaymentRequest{
		OrderID:       out.OrderID,
		Amount:        out.TotalAmount,
		TransactionID: randomID(t, "TXN-EXIT"),
	})
	require.NoError(t, err)

	whResp, whRaw := e.doJSON(t, http.MethodPost, "/webhooks/payment", whBody, map[string]string{
		"X-Signature": signWebhook(t, whBody),
	})
	require.Equal(t, http.StatusOK, whResp.StatusCode, "webhook body: %s", string(whRaw))

	token := extractExitQRPayload(t, whRaw)
	verifyExitQR(t, token, out.OrderID)
	return out.OrderID, token
}

func (e *TestEnv) exitProducts(t *testing.T) (*http.Response, []byte, ExitProductsResponse) {
	t.Helper()
	resp, raw := e.doJSON(t, http.MethodGet, "/exit-simulator/products", nil, nil)
	var out ExitProductsResponse
	_ = json.Unmarshal(raw, &out)
	return resp, raw, out
}

func (e *TestEnv) exitPreview(t *testing.T, qrPayload string) (*http.Response, []byte, ExitPreviewResponse) {
	t.Helper()
	resp, raw := e.doJSON(t, http.MethodPost, "/exit-simulator/preview", ExitPreviewRequest{
		ExitQRPayload: qrPayload,
	}, nil)
	var out ExitPreviewResponse
	_ = json.Unmarshal(raw, &out)
	return resp, raw, out
}

func (e *TestEnv) exitStart(t *testing.T, qrPayload, idempKey string) (*http.Response, []byte, ExitVerifyStartResponse) {
	t.Helper()
	headers := map[string]string{}
	if idempKey != "" {
		headers["Idempotency-Key"] = idempKey
	}
	resp, raw := e.doJSON(t, http.MethodPost, "/exit-simulator/verify", ExitVerifyStartRequest{
		Action:        "start",
		ExitQRPayload: qrPayload,
	}, headers)
	var out ExitVerifyStartResponse
	_ = json.Unmarshal(raw, &out)
	return resp, raw, out
}

func (e *TestEnv) exitFinish(t *testing.T, scanToken string, barcodes []string, idempKey string) (*http.Response, []byte, ExitVerifyFinishResponse) {
	t.Helper()
	headers := map[string]string{}
	if idempKey != "" {
		headers["Idempotency-Key"] = idempKey
	}
	resp, raw := e.doJSON(t, http.MethodPost, "/exit-simulator/verify", ExitVerifyFinishRequest{
		Action:          "finish",
		ScanToken:       scanToken,
		ScannedBarcodes: barcodes,
	}, headers)
	var out ExitVerifyFinishResponse
	_ = json.Unmarshal(raw, &out)
	return resp, raw, out
}

func assertExitError(t *testing.T, resp *http.Response, raw []byte, wantHTTP int, wantCode string, wantConfirmedAt bool) {
	t.Helper()
	require.Equal(t, wantHTTP, resp.StatusCode, "body: %s", string(raw))

	var errResp ExitErrorResponse
	require.NoError(t, json.Unmarshal(raw, &errResp), "unmarshal error body: %s", string(raw))
	require.Equal(t, wantCode, errResp.Error, "body: %s", string(raw))

	if wantConfirmedAt {
		require.NotNil(t, errResp.ConfirmedAt, "expected confirmed_at on %s: %s", wantCode, string(raw))
		require.False(t, errResp.ConfirmedAt.IsZero())
	} else {
		require.Nil(t, errResp.ConfirmedAt, "expected no confirmed_at on %s: %s", wantCode, string(raw))
	}
}

type phase1OrderSnapshot struct {
	OrderID         string
	Status          string
	PaidAt          *time.Time
	Stocks          map[string]int
	OrderItemsCount int
	OrderItemsSum   int
	TxnCount        int
}

func snapshotPhase1State(t *testing.T, db *pgxpool.Pool, orderID string, barcodes []string) phase1OrderSnapshot {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	snap := phase1OrderSnapshot{
		OrderID: orderID,
		Stocks:  make(map[string]int, len(barcodes)),
	}
	require.NoError(t, db.QueryRow(ctx, `SELECT status::text, paid_at FROM orders WHERE id = $1`, orderID).Scan(&snap.Status, &snap.PaidAt))
	require.NoError(t, db.QueryRow(ctx, `SELECT COUNT(*), COALESCE(SUM(subtotal), 0) FROM order_items WHERE order_id = $1`, orderID).Scan(&snap.OrderItemsCount, &snap.OrderItemsSum))
	require.NoError(t, db.QueryRow(ctx, `SELECT COUNT(*) FROM payment_transactions WHERE order_id = $1`, orderID).Scan(&snap.TxnCount))

	for _, bc := range barcodes {
		var stock int
		require.NoError(t, db.QueryRow(ctx, `SELECT stock FROM products WHERE barcode = $1`, bc).Scan(&stock), "stock for %s", bc)
		snap.Stocks[bc] = stock
	}
	return snap
}

func assertPhase1StateUnchanged(t *testing.T, db *pgxpool.Pool, want phase1OrderSnapshot) {
	t.Helper()
	barcodes := make([]string, 0, len(want.Stocks))
	for bc := range want.Stocks {
		barcodes = append(barcodes, bc)
	}
	sort.Strings(barcodes)

	got := snapshotPhase1State(t, db, want.OrderID, barcodes)
	require.Equal(t, want.Status, got.Status, "orders.status must stay unchanged")
	if want.PaidAt == nil {
		require.Nil(t, got.PaidAt)
	} else {
		require.NotNil(t, got.PaidAt)
		require.True(t, want.PaidAt.Equal(*got.PaidAt), "orders.paid_at must stay unchanged")
	}
	require.Equal(t, want.OrderItemsCount, got.OrderItemsCount, "order_items count must stay unchanged")
	require.Equal(t, want.OrderItemsSum, got.OrderItemsSum, "order_items subtotal sum must stay unchanged")
	require.Equal(t, want.TxnCount, got.TxnCount, "payment_transactions count must stay unchanged")
	require.Equal(t, want.Stocks, got.Stocks, "products.stock must stay unchanged")
}
