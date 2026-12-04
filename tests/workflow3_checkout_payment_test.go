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

func TestW3_01_ValidCheckoutCreatesPendingOrderAndVietQR(t *testing.T) {
	env := newContractEnv(t)
	cart := env.createCart(t)
	env.addItem(t, cart.CartID, "89345601", 2) // 20,000 VND

	before := time.Now().UTC()
	resp, raw, out := env.checkout(t, cart.CartID, randomID(t, "idemp"))
	require.Equal(t, http.StatusCreated, resp.StatusCode, "body: %s", string(raw))

	require.NotEmpty(t, out.OrderID)
	assert.Equal(t, "PENDING", out.Status)
	assert.Equal(t, 20000, out.TotalAmount)
	assert.NotEmpty(t, out.VietQR.QRURL)
	assert.NotEmpty(t, out.VietQR.DeepLink)
	assert.WithinDuration(t, before.Add(5*time.Minute), out.ExpiresAt, 45*time.Second)
}

func TestW3_02_Rule1_NoStockLockOnPending(t *testing.T) {
	env := newLiveEnv(t)
	cart := env.createCart(t)
	env.addItem(t, cart.CartID, "89345601", 2)

	resp, raw, _ := env.checkout(t, cart.CartID, randomID(t, "idemp"))
	require.Equal(t, http.StatusCreated, resp.StatusCode, "body: %s", string(raw))

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	var stock int
	require.NoError(t, env.DB.QueryRow(ctx, `SELECT stock FROM products WHERE barcode = '89345601'`).Scan(&stock))
	require.Equal(t, 50, stock, "Rule 1: stock must NOT be locked or decremented while order is PENDING")

	var cartStatus string
	require.NoError(t, env.DB.QueryRow(ctx, `SELECT status FROM carts WHERE id = $1`, cart.CartID).Scan(&cartStatus))
	require.Equal(t, "CHECKED_OUT", cartStatus)
}

func TestW3_03_CheckoutEmptyCartReturns400(t *testing.T) {
	env := newContractEnv(t)
	cart := env.createCart(t)

	resp, raw, _ := env.checkout(t, cart.CartID, randomID(t, "idemp"))
	require.Equal(t, http.StatusBadRequest, resp.StatusCode, "body: %s", string(raw))
}

func TestW3_04a_CheckoutSameIdempotencyKeyReplaysOrder(t *testing.T) {
	env := newLiveEnv(t)
	cart := env.createCart(t)
	env.addItem(t, cart.CartID, "89345601", 1)

	idempKey := randomID(t, "idemp")
	resp1, raw1, out1 := env.checkout(t, cart.CartID, idempKey)
	require.Equal(t, http.StatusCreated, resp1.StatusCode, "first checkout body: %s", string(raw1))
	require.NotEmpty(t, out1.OrderID)

	resp2, raw2, out2 := env.checkout(t, cart.CartID, idempKey)
	require.Contains(t, []int{http.StatusOK, http.StatusCreated}, resp2.StatusCode, "idempotent replay body: %s", string(raw2))
	require.Equal(t, out1.OrderID, out2.OrderID, "same Idempotency-Key must replay original order_id")

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	var orderCount int
	require.NoError(t, env.DB.QueryRow(ctx, `SELECT COUNT(*) FROM orders WHERE cart_id = $1`, cart.CartID).Scan(&orderCount))
	require.Equal(t, 1, orderCount, "must not create a duplicate order row")
}

func TestW3_04b_ConcurrentCheckoutOnSameCartCreatesSingleOrder(t *testing.T) {
	env := newLiveEnv(t)
	cart := env.createCart(t)
	env.addItem(t, cart.CartID, "89345601", 1)

	const callers = 2
	var wg sync.WaitGroup
	statuses := make([]int, callers)
	errs := make([]error, callers)

	wg.Add(callers)
	for i := 0; i < callers; i++ {
		i := i
		rawReq, err := json.Marshal(CheckoutRequest{CartID: cart.CartID})
		require.NoError(t, err)
		key := randomID(t, "race")
		go func() {
			defer wg.Done()
			code, _, reqErr := env.doRaw(http.MethodPost, "/orders/checkout", rawReq, map[string]string{
				"Idempotency-Key": key,
			})
			statuses[i] = code
			errs[i] = reqErr
		}()
	}
	wg.Wait()

	createdCount := 0
	for i := 0; i < callers; i++ {
		require.NoError(t, errs[i])
		if statuses[i] == http.StatusCreated {
			createdCount++
		}
	}
	require.Equal(t, 1, createdCount, "strictly one concurrent checkout may win 201 Created; got statuses %v", statuses)

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	var orderCount int
	require.NoError(t, env.DB.QueryRow(ctx, `SELECT COUNT(*) FROM orders WHERE cart_id = $1`, cart.CartID).Scan(&orderCount))
	require.Equal(t, 1, orderCount)
}

func TestW3_04c_CheckoutAlreadyCheckedOutCartDifferentKeyReturns400(t *testing.T) {
	env := newLiveEnv(t)
	cart := env.createCart(t)
	env.addItem(t, cart.CartID, "89345601", 1)

	resp1, raw1, _ := env.checkout(t, cart.CartID, randomID(t, "idemp-a"))
	require.Equal(t, http.StatusCreated, resp1.StatusCode, "body: %s", string(raw1))

	resp2, raw2, _ := env.checkout(t, cart.CartID, randomID(t, "idemp-b"))
	require.Equal(t, http.StatusBadRequest, resp2.StatusCode, "body: %s", string(raw2))

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	var orderCount int
	require.NoError(t, env.DB.QueryRow(ctx, `SELECT COUNT(*) FROM orders WHERE cart_id = $1`, cart.CartID).Scan(&orderCount))
	require.Equal(t, 1, orderCount)
}

func TestW3_05_Rule3_ImmutablePurchaseSnapshot(t *testing.T) {
	env := newLiveEnv(t)
	cart := env.createCart(t)
	env.addItem(t, cart.CartID, "89345601", 2) // 20,000 VND

	resp, raw, out := env.checkout(t, cart.CartID, randomID(t, "idemp"))
	require.Equal(t, http.StatusCreated, resp.StatusCode, "body: %s", string(raw))

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	// Change catalog price & name AFTER checkout.
	_, err := env.DB.Exec(ctx, `UPDATE products SET price = 99000, name = 'Mutated Name' WHERE barcode = '89345601'`)
	require.NoError(t, err)

	var totalAmount int
	require.NoError(t, env.DB.QueryRow(ctx, `SELECT total_amount FROM orders WHERE id = $1`, out.OrderID).Scan(&totalAmount))
	require.Equal(t, 20000, totalAmount)

	var snapName string
	var snapUnitPrice, snapSubtotal int
	err = env.DB.QueryRow(ctx, `
		SELECT product_name, unit_price, subtotal
		FROM order_items
		WHERE order_id = $1 AND barcode = '89345601'
	`, out.OrderID).Scan(&snapName, &snapUnitPrice, &snapSubtotal)
	require.NoError(t, err)
	assert.Equal(t, "Coca-Cola Can 330ml", snapName)
	assert.Equal(t, 10000, snapUnitPrice)
	assert.Equal(t, 20000, snapSubtotal)
}

func TestW3_06_MultiItemWebhookDecrementsStockWritesTxnAndIssuesExitQR(t *testing.T) {
	env := newLiveEnv(t)
	cart := env.createCart(t)
	env.addItem(t, cart.CartID, "89345601", 2) // 2 * 10,000 = 20,000 (stock 50 -> 48)
	env.addItem(t, cart.CartID, "89345602", 3) // 3 *  5,000 = 15,000 (stock 100 -> 97)

	chkResp, chkRaw, out := env.checkout(t, cart.CartID, randomID(t, "idemp"))
	require.Equal(t, http.StatusCreated, chkResp.StatusCode, "body: %s", string(chkRaw))
	require.Equal(t, 35000, out.TotalAmount)

	whBody, err := json.Marshal(WebhookPaymentRequest{
		OrderID:       out.OrderID,
		Amount:        35000,
		TransactionID: randomID(t, "TXN"),
	})
	require.NoError(t, err)

	whResp, whRaw := env.doJSON(t, http.MethodPost, "/webhooks/payment", whBody, map[string]string{
		"X-Signature": signWebhook(t, whBody),
	})
	require.Equal(t, http.StatusOK, whResp.StatusCode, "body: %s", string(whRaw))

	whToken := extractExitQRPayload(t, whRaw)
	whPaidAt := verifyExitQR(t, whToken, out.OrderID)
	assertExitQRMatchesDBPaidAt(t, env.DB, out.OrderID, whPaidAt)

	stResp, stRaw, st := env.getOrderStatus(t, out.OrderID)
	require.Equal(t, http.StatusOK, stResp.StatusCode, "body: %s", string(stRaw))
	require.Equal(t, "PAID", st.Status)
	require.NotNil(t, st.Receipt)
	require.Equal(t, whToken, st.Receipt.ExitQRPayload)
	verifyExitQR(t, st.Receipt.ExitQRPayload, out.OrderID)

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	var stock1, stock2 int
	require.NoError(t, env.DB.QueryRow(ctx, `SELECT stock FROM products WHERE barcode = '89345601'`).Scan(&stock1))
	require.NoError(t, env.DB.QueryRow(ctx, `SELECT stock FROM products WHERE barcode = '89345602'`).Scan(&stock2))
	assert.Equal(t, 48, stock1)
	assert.Equal(t, 97, stock2)

	var txnCount, txnAmount int
	var txnMemo, txnStatus string
	require.NoError(t, env.DB.QueryRow(ctx, `
		SELECT COUNT(*) FROM payment_transactions WHERE order_id = $1 AND status = 'SUCCESS'
	`, out.OrderID).Scan(&txnCount))
	require.Equal(t, 1, txnCount)

	require.NoError(t, env.DB.QueryRow(ctx, `
		SELECT amount, reference_memo, status FROM payment_transactions WHERE order_id = $1
	`, out.OrderID).Scan(&txnAmount, &txnMemo, &txnStatus))
	assert.Equal(t, 35000, txnAmount)
	assert.NotEmpty(t, txnMemo)
	assert.Equal(t, "SUCCESS", txnStatus)
}

func TestW3_07_PhysicalSaleAllowsNegativeStock(t *testing.T) {
	env := newLiveEnv(t)

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_, err := env.DB.Exec(ctx, `UPDATE products SET stock = 0 WHERE barcode = '89345603'`)
	require.NoError(t, err)

	cart := env.createCart(t)
	env.addItem(t, cart.CartID, "89345603", 1)

	chkResp, chkRaw, out := env.checkout(t, cart.CartID, randomID(t, "idemp"))
	require.Equal(t, http.StatusCreated, chkResp.StatusCode, "body: %s", string(chkRaw))

	whBody, err := json.Marshal(WebhookPaymentRequest{
		OrderID:       out.OrderID,
		Amount:        out.TotalAmount,
		TransactionID: randomID(t, "TXN"),
	})
	require.NoError(t, err)

	whResp, whRaw := env.doJSON(t, http.MethodPost, "/webhooks/payment", whBody, map[string]string{
		"X-Signature": signWebhook(t, whBody),
	})
	require.Equal(t, http.StatusOK, whResp.StatusCode, "body: %s", string(whRaw))

	var stock int
	require.NoError(t, env.DB.QueryRow(ctx, `SELECT stock FROM products WHERE barcode = '89345603'`).Scan(&stock))
	require.Equal(t, -1, stock)
}

func TestW3_08_Rule4_SequentialDuplicateWebhookIdempotency(t *testing.T) {
	env := newLiveEnv(t)
	cart := env.createCart(t)
	env.addItem(t, cart.CartID, "89345601", 2) // 20,000 VND

	chkResp, chkRaw, out := env.checkout(t, cart.CartID, randomID(t, "idemp"))
	require.Equal(t, http.StatusCreated, chkResp.StatusCode, "body: %s", string(chkRaw))

	whBody, err := json.Marshal(WebhookPaymentRequest{
		OrderID:       out.OrderID,
		Amount:        20000,
		TransactionID: randomID(t, "TXN-DUP"),
	})
	require.NoError(t, err)
	headers := map[string]string{"X-Signature": signWebhook(t, whBody)}

	resp1, raw1 := env.doJSON(t, http.MethodPost, "/webhooks/payment", whBody, headers)
	require.Equal(t, http.StatusOK, resp1.StatusCode, "first webhook body: %s", string(raw1))
	firstToken := extractExitQRPayload(t, raw1)
	paidAt := verifyExitQR(t, firstToken, out.OrderID)
	assertExitQRMatchesDBPaidAt(t, env.DB, out.OrderID, paidAt)

	resp2, raw2 := env.doJSON(t, http.MethodPost, "/webhooks/payment", whBody, headers)
	require.Equal(t, http.StatusOK, resp2.StatusCode, "duplicate webhook body: %s", string(raw2))
	secondToken := extractExitQRPayload(t, raw2)

	// Duplicate webhook must return the SAME token, not a freshly signed one.
	require.Equal(t, firstToken, secondToken)

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	var stock, txnCount int
	require.NoError(t, env.DB.QueryRow(ctx, `SELECT stock FROM products WHERE barcode = '89345601'`).Scan(&stock))
	require.Equal(t, 48, stock, "stock must decrement only once across duplicate webhooks")
	require.NoError(t, env.DB.QueryRow(ctx, `
		SELECT COUNT(*) FROM payment_transactions WHERE order_id = $1 AND status = 'SUCCESS'
	`, out.OrderID).Scan(&txnCount))
	require.Equal(t, 1, txnCount)
}

func TestW3_09_Rule4_ConcurrentWebhookBurstIdempotency(t *testing.T) {
	env := newLiveEnv(t)
	cart := env.createCart(t)
	env.addItem(t, cart.CartID, "89345601", 2)

	chkResp, chkRaw, out := env.checkout(t, cart.CartID, randomID(t, "idemp"))
	require.Equal(t, http.StatusCreated, chkResp.StatusCode, "body: %s", string(chkRaw))

	whBody, err := json.Marshal(WebhookPaymentRequest{
		OrderID:       out.OrderID,
		Amount:        out.TotalAmount,
		TransactionID: randomID(t, "TXN-BURST"),
	})
	require.NoError(t, err)
	headers := map[string]string{"X-Signature": signWebhook(t, whBody)}

	const workers = 5
	var wg sync.WaitGroup
	codes := make([]int, workers)
	bodies := make([][]byte, workers)
	errs := make([]error, workers)

	wg.Add(workers)
	for i := 0; i < workers; i++ {
		i := i
		go func() {
			defer wg.Done()
			code, b, reqErr := env.doRaw(http.MethodPost, "/webhooks/payment", whBody, headers)
			codes[i] = code
			bodies[i] = b
			errs[i] = reqErr
		}()
	}
	wg.Wait()

	okCount := 0
	var tokens []string
	for i := 0; i < workers; i++ {
		require.NoError(t, errs[i])
		if codes[i] == http.StatusOK {
			okCount++
			tokens = append(tokens, extractExitQRPayload(t, bodies[i]))
		}
	}
	require.GreaterOrEqual(t, okCount, 1, "at least one concurrent webhook must succeed; got codes %v", codes)

	// Post-burst retry must cleanly return 200 OK with the identical Exit QR token.
	retryResp, retryRaw := env.doJSON(t, http.MethodPost, "/webhooks/payment", whBody, headers)
	require.Equal(t, http.StatusOK, retryResp.StatusCode, "retry body: %s", string(retryRaw))
	retryToken := extractExitQRPayload(t, retryRaw)
	verifyExitQR(t, retryToken, out.OrderID)
	for _, tok := range tokens {
		require.Equal(t, retryToken, tok)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	var stock, txnCount int
	require.NoError(t, env.DB.QueryRow(ctx, `SELECT stock FROM products WHERE barcode = '89345601'`).Scan(&stock))
	require.Equal(t, 48, stock, "concurrent burst must decrement stock strictly once")
	require.NoError(t, env.DB.QueryRow(ctx, `
		SELECT COUNT(*) FROM payment_transactions WHERE order_id = $1 AND status = 'SUCCESS'
	`, out.OrderID).Scan(&txnCount))
	require.Equal(t, 1, txnCount)
}

func TestW3_10_WebhookRejectsMissingInvalidAndTamperedHMAC(t *testing.T) {
	env := newContractEnv(t)
	cart := env.createCart(t)
	env.addItem(t, cart.CartID, "89345601", 2)

	chkResp, chkRaw, out := env.checkout(t, cart.CartID, randomID(t, "idemp"))
	require.Equal(t, http.StatusCreated, chkResp.StatusCode, "body: %s", string(chkRaw))

	validBody, err := json.Marshal(WebhookPaymentRequest{
		OrderID:       out.OrderID,
		Amount:        20000,
		TransactionID: randomID(t, "TXN-BAD"),
	})
	require.NoError(t, err)
	validSig := signWebhook(t, validBody)

	t.Run("missing X-Signature", func(t *testing.T) {
		resp, raw := env.doJSON(t, http.MethodPost, "/webhooks/payment", validBody, nil)
		require.Equal(t, http.StatusUnauthorized, resp.StatusCode, "body: %s", string(raw))
	})

	t.Run("wrong X-Signature", func(t *testing.T) {
		resp, raw := env.doJSON(t, http.MethodPost, "/webhooks/payment", validBody, map[string]string{
			"X-Signature": randomHex(t, 32),
		})
		require.Equal(t, http.StatusUnauthorized, resp.StatusCode, "body: %s", string(raw))
	})

	t.Run("tampered body after signing", func(t *testing.T) {
		tamperedBody := []byte(strings.Replace(string(validBody), "20000", "10000", 1))
		resp, raw := env.doJSON(t, http.MethodPost, "/webhooks/payment", tamperedBody, map[string]string{
			"X-Signature": validSig,
		})
		require.Equal(t, http.StatusUnauthorized, resp.StatusCode, "body: %s", string(raw))
	})

	stResp, stRaw, st := env.getOrderStatus(t, out.OrderID)
	require.Equal(t, http.StatusOK, stResp.StatusCode, "body: %s", string(stRaw))
	require.Equal(t, "PENDING", st.Status)
}

func TestW3_11_WebhookRejectsAmountMismatch(t *testing.T) {
	env := newLiveEnv(t)
	cart := env.createCart(t)
	env.addItem(t, cart.CartID, "89345601", 2) // 20,000 VND

	chkResp, chkRaw, out := env.checkout(t, cart.CartID, randomID(t, "idemp"))
	require.Equal(t, http.StatusCreated, chkResp.StatusCode, "body: %s", string(chkRaw))

	badBody, err := json.Marshal(WebhookPaymentRequest{
		OrderID:       out.OrderID,
		Amount:        1000,
		TransactionID: randomID(t, "TXN-MISMATCH"),
	})
	require.NoError(t, err)

	resp, raw := env.doJSON(t, http.MethodPost, "/webhooks/payment", badBody, map[string]string{
		"X-Signature": signWebhook(t, badBody),
	})
	require.Equal(t, http.StatusBadRequest, resp.StatusCode, "body: %s", string(raw))

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	var status string
	var stock int
	require.NoError(t, env.DB.QueryRow(ctx, `SELECT status::text FROM orders WHERE id = $1`, out.OrderID).Scan(&status))
	require.Equal(t, "PENDING", status)
	require.NoError(t, env.DB.QueryRow(ctx, `SELECT stock FROM products WHERE barcode = '89345601'`).Scan(&stock))
	require.Equal(t, 50, stock)
}

func TestW3_12_SimulatedPayBypassAndIdempotency(t *testing.T) {
	env := newContractEnv(t)
	cart := env.createCart(t)
	env.addItem(t, cart.CartID, "89345601", 2)

	chkResp, chkRaw, out := env.checkout(t, cart.CartID, randomID(t, "idemp"))
	require.Equal(t, http.StatusCreated, chkResp.StatusCode, "body: %s", string(chkRaw))

	payResp, payRaw := env.doJSON(t, http.MethodPost, "/orders/"+out.OrderID+"/pay", SimulatePayRequest{Provider: "SIMULATED"}, nil)
	require.Equal(t, http.StatusOK, payResp.StatusCode, "body: %s", string(payRaw))

	token := extractExitQRPayload(t, payRaw)
	paidAt := verifyExitQR(t, token, out.OrderID)
	assertExitQRMatchesDBPaidAt(t, env.DB, out.OrderID, paidAt)

	// Re-calling simulated pay or polling status must return the identical Exit QR token.
	payResp2, payRaw2 := env.doJSON(t, http.MethodPost, "/orders/"+out.OrderID+"/pay", SimulatePayRequest{Provider: "SIMULATED"}, nil)
	require.Equal(t, http.StatusOK, payResp2.StatusCode, "body: %s", string(payRaw2))
	require.Equal(t, token, extractExitQRPayload(t, payRaw2))

	stResp, stRaw, st := env.getOrderStatus(t, out.OrderID)
	require.Equal(t, http.StatusOK, stResp.StatusCode, "body: %s", string(stRaw))
	require.Equal(t, "PAID", st.Status)
	require.NotNil(t, st.Receipt)
	require.Equal(t, token, st.Receipt.ExitQRPayload)

	if env.DB != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		var stock int
		require.NoError(t, env.DB.QueryRow(ctx, `SELECT stock FROM products WHERE barcode = '89345601'`).Scan(&stock))
		require.Equal(t, 48, stock)
	}
}

func TestW3_13_ExitQRFormatSignatureAndTamperChecks(t *testing.T) {
	env := newContractEnv(t)
	cart := env.createCart(t)
	env.addItem(t, cart.CartID, "89345602", 1)

	chkResp, chkRaw, out := env.checkout(t, cart.CartID, randomID(t, "idemp"))
	require.Equal(t, http.StatusCreated, chkResp.StatusCode, "body: %s", string(chkRaw))

	whBody, err := json.Marshal(WebhookPaymentRequest{
		OrderID:       out.OrderID,
		Amount:        out.TotalAmount,
		TransactionID: randomID(t, "TXN-QR"),
	})
	require.NoError(t, err)
	whResp, whRaw := env.doJSON(t, http.MethodPost, "/webhooks/payment", whBody, map[string]string{
		"X-Signature": signWebhook(t, whBody),
	})
	require.Equal(t, http.StatusOK, whResp.StatusCode, "body: %s", string(whRaw))

	token := extractExitQRPayload(t, whRaw)
	verifyExitQR(t, token, out.OrderID)

	secret := exitQRSecret(t)
	parts := strings.Split(token, "|")
	require.Len(t, parts, 4)

	// Tamper 1: mismatched order ID
	_, err = verifyExitQRToken(token, out.OrderID+"-OTHER", secret)
	require.Error(t, err)

	// Tamper 2: non-UTC offset timestamp (+07:00)
	nonUTCToken := "EXIT|" + parts[1] + "|2026-12-02T10:00:00+07:00|" + parts[3]
	_, err = verifyExitQRToken(nonUTCToken, out.OrderID, secret)
	require.Error(t, err)

	// Tamper 3: modified signature nibble
	flippedChar := "0"
	if parts[3][0] == '0' {
		flippedChar = "1"
	}
	badSigToken := "EXIT|" + parts[1] + "|" + parts[2] + "|" + flippedChar + parts[3][1:]
	_, err = verifyExitQRToken(badSigToken, out.OrderID, secret)
	require.Error(t, err)

	// Tamper 4: altered segment count
	_, err = verifyExitQRToken("EXIT|"+parts[1]+"|"+parts[2], out.OrderID, secret)
	require.Error(t, err)
}
