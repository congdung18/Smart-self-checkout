package postgres_test

import (
	"bytes"
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"

	"smart-self-checkout/internal/config"
	"smart-self-checkout/internal/domain"
	"smart-self-checkout/internal/repository/postgres"
	"smart-self-checkout/internal/service"
)

type unexpectedExitTx struct{ t *testing.T }

func (tx unexpectedExitTx) ExecTx(context.Context, func(context.Context) error) error {
	tx.t.Fatal("invalid barcode opened a transaction")
	return nil
}

func TestPostgres_ExitValidateBeforeTransaction(t *testing.T) {
	f := setupExit(t)
	key := f.key()
	token := f.start(key)
	svc := service.NewExitService(postgres.NewExitRepository(f.pool), unexpectedExitTx{t}, service.ExitServiceConfig{
		StoreID: "STORE-INT", SigningSecret: f.exitSecret, MaxScanItems: 500, TxTimeout: 3 * time.Second,
	})
	for _, bad := range [][]string{nil, {" "}, {f.barcode, "\x00"}, {"\xff"}, {strings.Repeat("đ", domain.MaxBarcodeChars+1)}} {
		if _, _, err := svc.Finish(context.Background(), key, token, bad); err != domain.ErrExitRequest {
			t.Fatalf("unexpected validation error: %v", err)
		}
	}
	f.assertAttempts(t, 0, 0)
}

func TestPostgres_ExitCheckoutWrongStore(t *testing.T) {
	e := newTestEnv(t, openTestPool(t), service.WithExitCheckout("STORE-INT", 500))
	ctx := context.Background()
	code := e.insertProduct(10, 2, true)
	wrong, err := e.cartSvc.CreateCart(ctx, nextID("store"))
	if err != nil {
		t.Fatal(err)
	}
	e.trackCart(wrong.CartID)
	if _, err := e.cartSvc.AddItem(ctx, wrong.CartID, code, 1); err != nil {
		t.Fatal(err)
	}
	key := nextID("checkout")
	const path = "/api/v1/orders/checkout"
	checkExit(t, requestExit(e.router, path, key, map[string]string{"cart_id": wrong.CartID}), 403, "STORE_MISMATCH")
	var status string
	var count int
	err = e.pool.QueryRow(ctx, "SELECT status,(SELECT count(*) FROM orders WHERE cart_id=$1) FROM carts WHERE id=$1", wrong.CartID).Scan(&status, &count)
	if err != nil || status != "ACTIVE" || count != 0 {
		t.Fatalf("cart=%s orders=%d err=%v", status, count, err)
	}
	correct := e.createCartWithItem(code, 1)
	checkExit(t, requestExit(e.router, path, key, map[string]string{"cart_id": correct}), 201, "")
}

func TestPostgres_ExitLargestEncodedBatch(t *testing.T) {
	f := setupExitWithLimits(t, config.MaxExitScanItems, 3*time.Second)
	key := f.key()
	token := f.start(key)
	barcode := `"` + strings.Repeat(`\uD83D\uDE00`, domain.MaxBarcodeChars) + `"`
	body := `{"action":"finish","scan_token":"` + token + `","scanned_barcodes":[` + strings.Repeat(barcode+",", config.MaxExitScanItems-1) + barcode + `]}`
	if len(body) > config.MaxJSONPayloadBytes {
		t.Fatal("maximum batch exceeds HTTP body budget")
	}
	oversized := strings.Replace(body, token, strings.Repeat("x", config.MaxJSONPayloadBytes), 1)
	checkExit(t, requestExit(f.api, exitPath+"verify", key, json.RawMessage(oversized)), 400, "INVALID_REQUEST")
	f.assertAttempts(t, 0, 0)
	rec := requestExit(f.api, exitPath+"verify", key, json.RawMessage(body))
	checkExit(t, rec, 201, "")
	f.assertAttempts(t, 1, 0)
}

func TestPostgres_ExitCheckoutLimit(t *testing.T) {
	const limit = 500
	ctx := context.Background()
	e := newTestEnv(t, openTestPool(t), service.WithExitCheckout("STORE-INT", limit))
	a, b := e.insertProduct(10, limit, true), e.insertProduct(10, 2, true)
	cart := e.createCartWithItem(a, limit-1)
	if _, err := e.cartSvc.AddItem(ctx, cart, b, 2); err != nil {
		t.Fatal(err)
	}
	key := nextID("checkout")
	body := map[string]string{"cart_id": cart}
	const path = "/api/v1/orders/checkout"
	checkExit(t, requestExit(e.router, path, key, body), 400, "CART_ITEM_LIMIT_EXCEEDED")
	var count int
	if err := e.pool.QueryRow(ctx, "SELECT count(*) FROM orders WHERE cart_id=$1", cart).Scan(&count); err != nil || count != 0 {
		t.Fatalf("orders after rejected checkout: %d, %v", count, err)
	}
	// The cart stays editable and the failed checkout does not consume the key.
	if _, err := e.cartSvc.UpdateItemQuantity(ctx, cart, b, 1); err != nil {
		t.Fatal(err)
	}
	rec := requestExit(e.router, path, key, body)
	checkExit(t, rec, 201, "")
	var order domain.CheckoutResult
	if err := json.Unmarshal(rec.Body.Bytes(), &order); err != nil || order.OrderID == "" {
		t.Fatal("missing order")
	}
	e.trackOrder(order.OrderID)
	checkExit(t, requestExit(e.router, path, key, body), 200, "")
}

func TestPostgres_ExitReplayAfterLimitDecrease(t *testing.T) {
	const limit = 500
	for _, result := range []string{"MATCH", "MISMATCH"} {
		t.Run(result, func(t *testing.T) {
			e := newTestEnv(t, openTestPool(t))
			code := e.insertProduct(10, limit, true)
			f := paidExitFixture(t, e, e.createCartWithItem(code, limit), code, limit, 3*time.Second)
			codes := slices.Repeat([]string{code}, limit)
			matches := 1
			if result == "MISMATCH" {
				codes[0] = "unknown"
				matches = 0
			}
			key := f.key()
			token := f.start(key)
			original := f.finish(key, token, codes...)
			checkExit(t, original, 201, "")
			f.api = exitRouter(e, limit-1, 3*time.Second)
			replay := f.finish(key, token, codes...)
			checkExit(t, replay, 200, "")
			if !bytes.Equal(replay.Body.Bytes(), original.Body.Bytes()) {
				t.Fatal("retry changed original response")
			}
			codes[1] = "other"
			checkExit(t, f.finish(key, token, codes...), 409, "IDEMPOTENCY_CONFLICT")
			checkExit(t, f.finish(key, token, codes[:limit-1]...), 409, "IDEMPOTENCY_CONFLICT")
			if matches == 0 {
				fresh := f.key()
				checkExit(t, f.finish(fresh, f.start(fresh), append(codes, code)...), 400, "INVALID_REQUEST")
			}
			f.assertAttempts(t, 1, matches)
		})
	}
}

func TestPostgres_ExitPaidBeforeLimitDecrease(t *testing.T) {
	const oldLimit, newLimit = 500, 100
	for _, scenario := range []string{"before_preview", "during_scan", "rescan"} {
		t.Run(scenario, func(t *testing.T) {
			ctx := context.Background()
			e := newTestEnv(t, openTestPool(t), service.WithExitCheckout("STORE-INT", oldLimit))
			a, b := e.insertProduct(10, oldLimit-1, true), e.insertProduct(20, 1, true)
			cart := e.createCartWithItem(a, oldLimit-1)
			if _, err := e.cartSvc.AddItem(ctx, cart, b, 1); err != nil {
				t.Fatal(err)
			}
			f := paidExitFixture(t, e, cart, a, oldLimit, 3*time.Second)
			if scenario != "during_scan" {
				f.api = exitRouter(e, newLimit, 3*time.Second)
			}
			checkExit(t, f.preview(f.qr), 200, "")
			key := f.key()
			token := f.start(key)
			if scenario == "during_scan" {
				f.api = exitRouter(e, newLimit, 3*time.Second)
			}
			codes := append(slices.Repeat([]string{a}, oldLimit-1), b)
			attempts := 0
			if scenario == "rescan" {
				checkExit(t, f.finish(key, token, append(codes, a)...), 400, "INVALID_REQUEST")
				f.assertAttempts(t, 0, 0)
				wrong := slices.Clone(codes)
				wrong[len(wrong)-1] = a
				checkExit(t, f.finish(key, token, wrong...), 201, "")
				f.assertAttempts(t, 1, 0)
				attempts++
				key = f.key()
				token = f.start(key)
			}
			match := f.finish(key, token, codes...)
			checkExit(t, match, 201, "")
			retry := f.finish(key, token, codes...)
			checkExit(t, retry, 200, "")
			if !bytes.Equal(match.Body.Bytes(), retry.Body.Bytes()) {
				t.Fatal("retry changed confirmed result")
			}
			f.assertAttempts(t, attempts+1, 1)
		})
	}
}
