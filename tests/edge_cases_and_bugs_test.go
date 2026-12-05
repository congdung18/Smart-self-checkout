package tests_test

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestEdge_01_ResourceNotFoundAcrossAllEndpoints(t *testing.T) {
	env := newContractEnv(t)
	missingCart := "CRT-nonexistent-999"
	missingOrder := "ORD-nonexistent-999"

	t.Run("missing cart returns 404 across cart and checkout endpoints", func(t *testing.T) {
		r1, b1 := env.doJSON(t, http.MethodPost, "/carts/"+missingCart+"/items", AddItemRequest{Barcode: "89345601", Quantity: 1}, nil)
		assert.Equal(t, http.StatusNotFound, r1.StatusCode, "POST add item: %s", string(b1))

		r2, b2 := env.doJSON(t, http.MethodPatch, "/carts/"+missingCart+"/items/89345601", UpdateQtyRequest{Quantity: 2}, nil)
		assert.Equal(t, http.StatusNotFound, r2.StatusCode, "PATCH item: %s", string(b2))

		r3, b3 := env.doJSON(t, http.MethodDelete, "/carts/"+missingCart+"/items/89345601", nil, nil)
		assert.Equal(t, http.StatusNotFound, r3.StatusCode, "DELETE item: %s", string(b3))

		r4, b4 := env.doJSON(t, http.MethodDelete, "/carts/"+missingCart, nil, nil)
		assert.Equal(t, http.StatusNotFound, r4.StatusCode, "DELETE cart: %s", string(b4))

		r5, b5, _ := env.checkout(t, missingCart, randomID(t, "idemp-404"))
		assert.Equal(t, http.StatusNotFound, r5.StatusCode, "POST checkout: %s", string(b5))
	})

	t.Run("missing order returns 404 across status, cancel, pay, and webhook", func(t *testing.T) {
		r1, b1, _ := env.getOrderStatus(t, missingOrder)
		assert.Equal(t, http.StatusNotFound, r1.StatusCode, "GET status: %s", string(b1))

		r2, b2 := env.doJSON(t, http.MethodPost, "/orders/"+missingOrder+"/cancel", nil, nil)
		assert.Equal(t, http.StatusNotFound, r2.StatusCode, "POST cancel: %s", string(b2))

		r3, b3 := env.doJSON(t, http.MethodPost, "/orders/"+missingOrder+"/pay", SimulatePayRequest{Provider: "SIMULATED"}, nil)
		assert.Equal(t, http.StatusNotFound, r3.StatusCode, "POST pay: %s", string(b3))

		whBody, err := json.Marshal(WebhookPaymentRequest{
			OrderID:       missingOrder,
			Amount:        10000,
			TransactionID: randomID(t, "TXN-404"),
		})
		require.NoError(t, err)
		r4, b4 := env.doJSON(t, http.MethodPost, "/webhooks/payment", whBody, map[string]string{
			"X-Signature": signWebhook(t, whBody),
		})
		assert.Equal(t, http.StatusNotFound, r4.StatusCode, "POST webhook: %s", string(b4))
	})
}

func TestEdge_02_MalformedJSONAndInvalidWebhookFieldsReturn400(t *testing.T) {
	env := newContractEnv(t)
	cart := env.createCart(t)
	badJSON := []byte(`{"broken":`)

	t.Run("malformed JSON payloads return 400", func(t *testing.T) {
		r1, b1 := env.doJSON(t, http.MethodPost, "/carts", badJSON, nil)
		assert.Equal(t, http.StatusBadRequest, r1.StatusCode, "POST /carts: %s", string(b1))

		r2, b2 := env.doJSON(t, http.MethodPost, "/carts/"+cart.CartID+"/items", badJSON, nil)
		assert.Equal(t, http.StatusBadRequest, r2.StatusCode, "POST /carts/items: %s", string(b2))

		r3, b3 := env.doJSON(t, http.MethodPatch, "/carts/"+cart.CartID+"/items/89345601", badJSON, nil)
		assert.Equal(t, http.StatusBadRequest, r3.StatusCode, "PATCH /carts/items: %s", string(b3))

		r4, b4 := env.doJSON(t, http.MethodPost, "/orders/checkout", badJSON, nil)
		assert.Equal(t, http.StatusBadRequest, r4.StatusCode, "POST /checkout: %s", string(b4))

		r5, b5 := env.doJSON(t, http.MethodPost, "/webhooks/payment", badJSON, map[string]string{
			"X-Signature": signWebhook(t, badJSON),
		})
		assert.Equal(t, http.StatusBadRequest, r5.StatusCode, "POST /webhooks/payment: %s", string(b5))
	})

	t.Run("signed webhook with invalid required fields returns 400", func(t *testing.T) {
		payCart := env.createCart(t)
		env.addItem(t, payCart.CartID, "89345601", 1)
		chkResp, chkRaw, pendingOrder := env.checkout(t, payCart.CartID, randomID(t, "edge-wh-400"))
		require.Equal(t, http.StatusCreated, chkResp.StatusCode, "checkout body: %s", string(chkRaw))

		for _, tc := range []struct {
			name string
			req  WebhookPaymentRequest
		}{
			{name: "zero amount on non-zero order", req: WebhookPaymentRequest{OrderID: pendingOrder.OrderID, Amount: 0, TransactionID: randomID(t, "TXN-ZERO")}},
			{name: "negative amount", req: WebhookPaymentRequest{OrderID: pendingOrder.OrderID, Amount: -100, TransactionID: randomID(t, "TXN-NEG")}},
			{name: "empty order_id", req: WebhookPaymentRequest{OrderID: "", Amount: 10000, TransactionID: randomID(t, "TXN-EMPTY-ORD")}},
			{name: "empty transaction_id", req: WebhookPaymentRequest{OrderID: pendingOrder.OrderID, Amount: 10000, TransactionID: ""}},
		} {
			t.Run(tc.name, func(t *testing.T) {
				raw, err := json.Marshal(tc.req)
				require.NoError(t, err)
				resp, body := env.doJSON(t, http.MethodPost, "/webhooks/payment", raw, map[string]string{
					"X-Signature": signWebhook(t, raw),
				})
				require.Equal(t, http.StatusBadRequest, resp.StatusCode, "body: %s", string(body))
			})
		}
	})
}

func TestEdge_03_CartMutationsBlockedAfterCheckoutAndAbandon(t *testing.T) {
	env := newContractEnv(t)

	assertMutationsBlocked := func(t *testing.T, cartID string) {
		t.Helper()
		r1, b1 := env.doJSON(t, http.MethodPost, "/carts/"+cartID+"/items", AddItemRequest{Barcode: "89345602", Quantity: 1}, nil)
		assert.Equal(t, http.StatusBadRequest, r1.StatusCode, "add item after lock: %s", string(b1))

		r2, b2 := env.doJSON(t, http.MethodPatch, "/carts/"+cartID+"/items/89345601", UpdateQtyRequest{Quantity: 3}, nil)
		assert.Equal(t, http.StatusBadRequest, r2.StatusCode, "patch item after lock: %s", string(b2))

		r3, b3 := env.doJSON(t, http.MethodDelete, "/carts/"+cartID+"/items/89345601", nil, nil)
		assert.Equal(t, http.StatusBadRequest, r3.StatusCode, "delete item after lock: %s", string(b3))

		r4, b4 := env.doJSON(t, http.MethodDelete, "/carts/"+cartID, nil, nil)
		assert.Equal(t, http.StatusBadRequest, r4.StatusCode, "abandon after lock: %s", string(b4))
	}

	t.Run("after checkout (CHECKED_OUT)", func(t *testing.T) {
		cart := env.createCart(t)
		env.addItem(t, cart.CartID, "89345601", 1)
		chkResp, chkRaw, _ := env.checkout(t, cart.CartID, randomID(t, "edge-lock"))
		require.Equal(t, http.StatusCreated, chkResp.StatusCode, "body: %s", string(chkRaw))
		assertMutationsBlocked(t, cart.CartID)
	})

	t.Run("after abandon (ABANDONED)", func(t *testing.T) {
		cart := env.createCart(t)
		env.addItem(t, cart.CartID, "89345601", 1)
		delResp, delRaw := env.doJSON(t, http.MethodDelete, "/carts/"+cart.CartID, nil, nil)
		require.Equal(t, http.StatusOK, delResp.StatusCode, "body: %s", string(delRaw))
		assertMutationsBlocked(t, cart.CartID)
	})
}

func TestEdge_04_CreateCartEmptyBodyUsesDefaultStoreID(t *testing.T) {
	env := newContractEnv(t)

	resp, raw := env.doJSON(t, http.MethodPost, "/carts", map[string]any{}, nil)
	require.Equal(t, http.StatusCreated, resp.StatusCode, "body: %s", string(raw))

	var cart CartResponse
	require.NoError(t, json.Unmarshal(raw, &cart))
	require.NotEmpty(t, cart.CartID)
	require.NotEmpty(t, cart.StoreID)
	require.Equal(t, "ACTIVE", cart.Status)
}

func TestEdge_05_EAN13SeededBarcodesSupported(t *testing.T) {
	env := newLiveEnv(t)
	cart := env.createCart(t)

	env.addItem(t, cart.CartID, "8934588012112", 1)            // 10,000 VND
	updated := env.addItem(t, cart.CartID, "8934563138164", 1) // 15,000 VND
	require.Len(t, updated.Items, 2)
	require.Equal(t, 25000, updated.TotalAmount)

	chkResp, chkRaw, out := env.checkout(t, cart.CartID, randomID(t, "ean13"))
	require.Equal(t, http.StatusCreated, chkResp.StatusCode, "body: %s", string(chkRaw))
	require.Equal(t, 25000, out.TotalAmount)

	whBody, err := json.Marshal(WebhookPaymentRequest{
		OrderID:       out.OrderID,
		Amount:        25000,
		TransactionID: randomID(t, "TXN-EAN13"),
	})
	require.NoError(t, err)
	whResp, whRaw := env.doJSON(t, http.MethodPost, "/webhooks/payment", whBody, map[string]string{
		"X-Signature": signWebhook(t, whBody),
	})
	require.Equal(t, http.StatusOK, whResp.StatusCode, "body: %s", string(whRaw))

	token := extractExitQRPayload(t, whRaw)
	paidAt := verifyExitQR(t, token, out.OrderID)
	assertExitQRMatchesDBPaidAt(t, env.DB, out.OrderID, paidAt)

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	var s1, s2 int
	require.NoError(t, env.DB.QueryRow(ctx, `SELECT stock FROM products WHERE barcode = '8934588012112'`).Scan(&s1))
	require.NoError(t, env.DB.QueryRow(ctx, `SELECT stock FROM products WHERE barcode = '8934563138164'`).Scan(&s2))
	assert.Equal(t, 99, s1)
	assert.Equal(t, 79, s2)
}

func TestEdge_06_InvalidOrderStateTransitions(t *testing.T) {
	env := newLiveEnv(t)

	t.Run("cancel PAID order returns 409 and preserves PAID state", func(t *testing.T) {
		cart := env.createCart(t)
		env.addItem(t, cart.CartID, "89345601", 2)
		chkResp, chkRaw, out := env.checkout(t, cart.CartID, randomID(t, "st-paid"))
		require.Equal(t, http.StatusCreated, chkResp.StatusCode, "body: %s", string(chkRaw))

		payResp, payRaw := env.doJSON(t, http.MethodPost, "/orders/"+out.OrderID+"/pay", SimulatePayRequest{Provider: "SIMULATED"}, nil)
		require.Equal(t, http.StatusOK, payResp.StatusCode, "body: %s", string(payRaw))

		cancelResp, cancelRaw := env.doJSON(t, http.MethodPost, "/orders/"+out.OrderID+"/cancel", nil, nil)
		require.Equal(t, http.StatusConflict, cancelResp.StatusCode, "body: %s", string(cancelRaw))

		_, _, st := env.getOrderStatus(t, out.OrderID)
		require.Equal(t, "PAID", st.Status)
	})

	t.Run("cancel CANCELLED and pay CANCELLED return 409", func(t *testing.T) {
		cart := env.createCart(t)
		env.addItem(t, cart.CartID, "89345602", 1)
		chkResp, chkRaw, out := env.checkout(t, cart.CartID, randomID(t, "st-canc"))
		require.Equal(t, http.StatusCreated, chkResp.StatusCode, "body: %s", string(chkRaw))

		c1, b1 := env.doJSON(t, http.MethodPost, "/orders/"+out.OrderID+"/cancel", nil, nil)
		require.Equal(t, http.StatusOK, c1.StatusCode, "body: %s", string(b1))

		c2, b2 := env.doJSON(t, http.MethodPost, "/orders/"+out.OrderID+"/cancel", nil, nil)
		require.Equal(t, http.StatusConflict, c2.StatusCode, "double cancel body: %s", string(b2))

		p1, pb1 := env.doJSON(t, http.MethodPost, "/orders/"+out.OrderID+"/pay", SimulatePayRequest{Provider: "SIMULATED"}, nil)
		require.Equal(t, http.StatusConflict, p1.StatusCode, "pay cancelled body: %s", string(pb1))
	})

	t.Run("pay EXPIRED order returns 410 Gone and preserves stock", func(t *testing.T) {
		cart := env.createCart(t)
		env.addItem(t, cart.CartID, "89345603", 2)
		chkResp, chkRaw, out := env.checkout(t, cart.CartID, randomID(t, "st-exp"))
		require.Equal(t, http.StatusCreated, chkResp.StatusCode, "body: %s", string(chkRaw))

		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_, err := env.DB.Exec(ctx, `UPDATE orders SET expires_at = NOW() - INTERVAL '1 second' WHERE id = $1`, out.OrderID)
		require.NoError(t, err)

		payResp, payRaw := env.doJSON(t, http.MethodPost, "/orders/"+out.OrderID+"/pay", SimulatePayRequest{Provider: "SIMULATED"}, nil)
		require.Equal(t, http.StatusGone, payResp.StatusCode, "body: %s", string(payRaw))

		var stock int
		require.NoError(t, env.DB.QueryRow(ctx, `SELECT stock FROM products WHERE barcode = '89345603'`).Scan(&stock))
		require.Equal(t, 40, stock)
	})
}

func TestEdge_07_CancelExpiredOrderPersistsExpiredState(t *testing.T) {
	env := newLiveEnv(t)
	cart := env.createCart(t)
	env.addItem(t, cart.CartID, "89345601", 1)

	chkResp, chkRaw, out := env.checkout(t, cart.CartID, randomID(t, "canc-exp"))
	require.Equal(t, http.StatusCreated, chkResp.StatusCode, "body: %s", string(chkRaw))

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_, err := env.DB.Exec(ctx, `UPDATE orders SET expires_at = NOW() - INTERVAL '1 second' WHERE id = $1`, out.OrderID)
	require.NoError(t, err)

	cancelResp, cancelRaw := env.doJSON(t, http.MethodPost, "/orders/"+out.OrderID+"/cancel", nil, nil)
	require.Equal(t, http.StatusGone, cancelResp.StatusCode, "body: %s", string(cancelRaw))

	// If CancelOrder updates status inside ExecTx before returning ErrOrderExpired,
	// returning an error rolls back the transaction and leaves orders.status = 'PENDING'.
	var dbStatus string
	require.NoError(t, env.DB.QueryRow(ctx, `SELECT status::text FROM orders WHERE id = $1`, out.OrderID).Scan(&dbStatus))
	require.Equal(t, "EXPIRED", dbStatus, "cancel on expired order must persist EXPIRED state in DB")
}

func TestEdge_08_CrossOrderTransactionIDReplayRejected(t *testing.T) {
	env := newLiveEnv(t)

	// 1. Pay Order A with sharedTxnID
	cartA := env.createCart(t)
	env.addItem(t, cartA.CartID, "89345602", 1) // 5,000 VND
	chkA, rawA, orderA := env.checkout(t, cartA.CartID, randomID(t, "cross-a"))
	require.Equal(t, http.StatusCreated, chkA.StatusCode, "body: %s", string(rawA))

	sharedTxnID := randomID(t, "TXN-SHARED")
	whBodyA, err := json.Marshal(WebhookPaymentRequest{
		OrderID:       orderA.OrderID,
		Amount:        5000,
		TransactionID: sharedTxnID,
	})
	require.NoError(t, err)
	whRespA, whRawA := env.doJSON(t, http.MethodPost, "/webhooks/payment", whBodyA, map[string]string{
		"X-Signature": signWebhook(t, whBodyA),
	})
	require.Equal(t, http.StatusOK, whRespA.StatusCode, "Order A webhook body: %s", string(whRawA))

	// 2. Create unpaid Order B (20,000 VND) and replay Order A's transaction_id against Order B!
	cartB := env.createCart(t)
	env.addItem(t, cartB.CartID, "89345601", 2) // 20,000 VND
	chkB, rawB, orderB := env.checkout(t, cartB.CartID, randomID(t, "cross-b"))
	require.Equal(t, http.StatusCreated, chkB.StatusCode, "body: %s", string(rawB))

	whBodyB, err := json.Marshal(WebhookPaymentRequest{
		OrderID:       orderB.OrderID,
		Amount:        20000,
		TransactionID: sharedTxnID,
	})
	require.NoError(t, err)
	whRespB, whRawB := env.doJSON(t, http.MethodPost, "/webhooks/payment", whBodyB, map[string]string{
		"X-Signature": signWebhook(t, whBodyB),
	})

	// Must reject cross-order transaction_id reuse (409/400) — NEVER return 200 OK or an Exit QR for unpaid Order B!
	require.Contains(t, []int{http.StatusBadRequest, http.StatusConflict}, whRespB.StatusCode,
		"cross-order transaction_id replay must be rejected instead of issuing Exit QR; body: %s", string(whRawB))

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	var statusB string
	require.NoError(t, env.DB.QueryRow(ctx, `SELECT status::text FROM orders WHERE id = $1`, orderB.OrderID).Scan(&statusB))
	require.Equal(t, "PENDING", statusB)
}

func TestEdge_09_QuantityOverflowReturns400WithoutPoisoningCart(t *testing.T) {
	env := newLiveEnv(t)
	cart := env.createCart(t)
	env.addItem(t, cart.CartID, "89345602", 1) // 5,000 VND

	// 300,000 * 10,000 VND = 3,000,000,000 > PostgreSQL INT32 max (2,147,483,647)
	resp, raw := env.doJSON(t, http.MethodPost, "/carts/"+cart.CartID+"/items", AddItemRequest{
		Barcode:  "89345601",
		Quantity: 300000,
	}, nil)
	require.Equal(t, http.StatusBadRequest, resp.StatusCode,
		"overflowing quantity should return 400 Bad Request, not 500; body: %s", string(raw))

	// Cart must still remain usable afterwards (not poisoned by a partial INSERT into cart_items).
	recovered := env.addItem(t, cart.CartID, "89345602", 1)
	require.Equal(t, 10000, recovered.TotalAmount)
}

func TestEdge_10_OverlongStoreIDAndTransactionIDReturn400Not500(t *testing.T) {
	env := newLiveEnv(t)

	t.Run("overlong store_id (> VARCHAR(32)) returns 400", func(t *testing.T) {
		longStoreID := strings.Repeat("S", 40)
		resp, raw := env.doJSON(t, http.MethodPost, "/carts", CreateCartRequest{StoreID: longStoreID}, nil)
		require.Equal(t, http.StatusBadRequest, resp.StatusCode, "body: %s", string(raw))
	})

	t.Run("overlong transaction_id (> VARCHAR(64)) returns 400", func(t *testing.T) {
		cart := env.createCart(t)
		env.addItem(t, cart.CartID, "89345602", 1)
		chkResp, chkRaw, out := env.checkout(t, cart.CartID, randomID(t, "long-txn"))
		require.Equal(t, http.StatusCreated, chkResp.StatusCode, "body: %s", string(chkRaw))

		whBody, err := json.Marshal(WebhookPaymentRequest{
			OrderID:       out.OrderID,
			Amount:        out.TotalAmount,
			TransactionID: strings.Repeat("T", 80),
		})
		require.NoError(t, err)
		whResp, whRaw := env.doJSON(t, http.MethodPost, "/webhooks/payment", whBody, map[string]string{
			"X-Signature": signWebhook(t, whBody),
		})
		require.Equal(t, http.StatusBadRequest, whResp.StatusCode, "body: %s", string(whRaw))
	})
}

func TestEdge_11_CrossCartIdempotencyKeyCollisionSafe(t *testing.T) {
	env := newLiveEnv(t)

	cartA := env.createCart(t)
	env.addItem(t, cartA.CartID, "89345602", 1) // 5,000 VND

	cartB := env.createCart(t)
	env.addItem(t, cartB.CartID, "89345601", 2) // 20,000 VND

	sharedKey := randomID(t, "shared-idemp")

	respA, rawA, outA := env.checkout(t, cartA.CartID, sharedKey)
	require.Equal(t, http.StatusCreated, respA.StatusCode, "Cart A checkout: %s", string(rawA))

	respB, rawB, outB := env.checkout(t, cartB.CartID, sharedKey)
	if respB.StatusCode == http.StatusCreated {
		require.NotEqual(t, outA.OrderID, outB.OrderID, "Cart B must not receive Cart A's order")
		require.Equal(t, 20000, outB.TotalAmount)
	} else {
		require.Contains(t, []int{http.StatusBadRequest, http.StatusConflict, http.StatusUnprocessableEntity}, respB.StatusCode,
			"reusing Cart A's Idempotency-Key on Cart B must reject cleanly instead of returning Cart A's order; body: %s", string(rawB))
	}
}

func TestEdge_12_ConcurrentPayVsExpiryNeverCorruptsPaidOrder(t *testing.T) {
	env := newLiveEnv(t)

	const rounds = 5
	for round := 0; round < rounds; round++ {
		resetDatabase(t, env.DB)

		cart := env.createCart(t)
		env.addItem(t, cart.CartID, "89345601", 1) // 10,000 VND
		chkResp, chkRaw, out := env.checkout(t, cart.CartID, randomID(t, "race-exp"))
		require.Equal(t, http.StatusCreated, chkResp.StatusCode, "body: %s", string(chkRaw))

		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		_, err := env.DB.Exec(ctx, `UPDATE orders SET expires_at = NOW() + INTERVAL '50 milliseconds' WHERE id = $1`, out.OrderID)
		require.NoError(t, err)
		cancel()

		whBody, err := json.Marshal(WebhookPaymentRequest{
			OrderID:       out.OrderID,
			Amount:        out.TotalAmount,
			TransactionID: randomID(t, "TXN-RACE-EXP"),
		})
		require.NoError(t, err)
		headers := map[string]string{"X-Signature": signWebhook(t, whBody)}

		var wg sync.WaitGroup
		wg.Add(3)
		// Goroutine 1: payment webhook near the expiry boundary
		go func() {
			defer wg.Done()
			time.Sleep(45 * time.Millisecond)
			_, _, _ = env.doRaw(http.MethodPost, "/webhooks/payment", whBody, headers)
		}()
		// Goroutines 2 & 3: continuous lazy status polling across the boundary
		for p := 0; p < 2; p++ {
			go func() {
				defer wg.Done()
				for i := 0; i < 6; i++ {
					_, _, _ = env.doRaw(http.MethodGet, "/orders/"+out.OrderID+"/status", nil, nil)
					time.Sleep(15 * time.Millisecond)
				}
			}()
		}
		wg.Wait()

		ctx2, cancel2 := context.WithTimeout(context.Background(), 5*time.Second)
		var txnCount, stock int
		var dbStatus string
		var paidAt *time.Time
		require.NoError(t, env.DB.QueryRow(ctx2, `SELECT COUNT(*) FROM payment_transactions WHERE order_id = $1 AND status = 'SUCCESS'`, out.OrderID).Scan(&txnCount))
		require.NoError(t, env.DB.QueryRow(ctx2, `SELECT status::text, paid_at FROM orders WHERE id = $1`, out.OrderID).Scan(&dbStatus, &paidAt))
		require.NoError(t, env.DB.QueryRow(ctx2, `SELECT stock FROM products WHERE barcode = '89345601'`).Scan(&stock))
		cancel2()

		if txnCount == 1 {
			require.Equal(t, "PAID", dbStatus, "paid order must never be overwritten to EXPIRED by concurrent GetStatus")
			require.NotNil(t, paidAt, "paid order must keep non-nil paid_at")
			require.Equal(t, 49, stock)
		} else {
			require.Equal(t, 0, txnCount)
			require.Equal(t, 50, stock)
		}
	}
}
