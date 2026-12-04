package tests_test

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestE2E_01_GoldenBankWebhookJourney(t *testing.T) {
	env := newContractEnv(t)

	// 1. Start shopping cart and scan 3 items.
	cart := env.createCart(t)
	env.addItem(t, cart.CartID, "89345601", 1) // 10,000
	env.addItem(t, cart.CartID, "89345602", 2) // 10,000
	env.addItem(t, cart.CartID, "89345605", 1) //  4,500

	// 2. Edit 1 item and delete 1 item.
	patchResp, patchRaw := env.doJSON(t, http.MethodPatch, "/carts/"+cart.CartID+"/items/89345601", UpdateQtyRequest{Quantity: 2}, nil)
	require.Equal(t, http.StatusOK, patchResp.StatusCode, "body: %s", string(patchRaw))

	delResp, delRaw := env.doJSON(t, http.MethodDelete, "/carts/"+cart.CartID+"/items/89345605", nil, nil)
	require.Equal(t, http.StatusOK, delResp.StatusCode, "body: %s", string(delRaw))

	var edited CartResponse
	require.NoError(t, json.Unmarshal(delRaw, &edited))
	require.Equal(t, 30000, edited.TotalAmount) // 2*10,000 + 2*5,000

	// 3. Checkout -> PENDING order.
	chkResp, chkRaw, out := env.checkout(t, cart.CartID, randomID(t, "e2e-idemp"))
	require.Equal(t, http.StatusCreated, chkResp.StatusCode, "body: %s", string(chkRaw))
	require.Equal(t, 30000, out.TotalAmount)

	// 4. First status poll -> PENDING.
	stResp1, stRaw1, st1 := env.getOrderStatus(t, out.OrderID)
	require.Equal(t, http.StatusOK, stResp1.StatusCode, "body: %s", string(stRaw1))
	require.Equal(t, "PENDING", st1.Status)

	// 5. Bank sends signed webhook.
	whBody, err := json.Marshal(WebhookPaymentRequest{
		OrderID:       out.OrderID,
		Amount:        30000,
		TransactionID: randomID(t, "TXN-E2E"),
	})
	require.NoError(t, err)
	whResp, whRaw := env.doJSON(t, http.MethodPost, "/webhooks/payment", whBody, map[string]string{
		"X-Signature": signWebhook(t, whBody),
	})
	require.Equal(t, http.StatusOK, whResp.StatusCode, "body: %s", string(whRaw))

	whToken := extractExitQRPayload(t, whRaw)
	paidAt := verifyExitQR(t, whToken, out.OrderID)
	assertExitQRMatchesDBPaidAt(t, env.DB, out.OrderID, paidAt)

	// 6. Final poll -> PAID + identical Exit QR payload.
	stResp2, stRaw2, st2 := env.getOrderStatus(t, out.OrderID)
	require.Equal(t, http.StatusOK, stResp2.StatusCode, "body: %s", string(stRaw2))
	require.Equal(t, "PAID", st2.Status)
	require.NotNil(t, st2.Receipt)
	require.Equal(t, whToken, st2.Receipt.ExitQRPayload)

	if env.DB != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		var s1, s2 int
		require.NoError(t, env.DB.QueryRow(ctx, `SELECT stock FROM products WHERE barcode = '89345601'`).Scan(&s1))
		require.NoError(t, env.DB.QueryRow(ctx, `SELECT stock FROM products WHERE barcode = '89345602'`).Scan(&s2))
		assert.Equal(t, 48, s1)
		assert.Equal(t, 98, s2)
	}
}

func TestE2E_02_ClassroomSimulatedPayJourney(t *testing.T) {
	env := newContractEnv(t)

	cart := env.createCart(t)
	env.addItem(t, cart.CartID, "89345604", 2) // 2 * 8,000 = 16,000

	chkResp, chkRaw, out := env.checkout(t, cart.CartID, randomID(t, "e2e-sim"))
	require.Equal(t, http.StatusCreated, chkResp.StatusCode, "body: %s", string(chkRaw))

	payResp, payRaw := env.doJSON(t, http.MethodPost, "/orders/"+out.OrderID+"/pay", SimulatePayRequest{Provider: "SIMULATED"}, nil)
	require.Equal(t, http.StatusOK, payResp.StatusCode, "body: %s", string(payRaw))

	token := extractExitQRPayload(t, payRaw)
	paidAt := verifyExitQR(t, token, out.OrderID)
	assertExitQRMatchesDBPaidAt(t, env.DB, out.OrderID, paidAt)

	stResp, stRaw, st := env.getOrderStatus(t, out.OrderID)
	require.Equal(t, http.StatusOK, stResp.StatusCode, "body: %s", string(stRaw))
	require.Equal(t, "PAID", st.Status)
	require.NotNil(t, st.Receipt)
	require.Equal(t, token, st.Receipt.ExitQRPayload)

	if env.DB != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		var stock int
		require.NoError(t, env.DB.QueryRow(ctx, `SELECT stock FROM products WHERE barcode = '89345604'`).Scan(&stock))
		require.Equal(t, 58, stock)
	}
}

func TestE2E_03_ExpiredOrderRecoveryJourney(t *testing.T) {
	env := newLiveEnv(t)

	// Shopper A starts Cart A, checks out, then abandons until TTL expires.
	cartA := env.createCart(t)
	env.addItem(t, cartA.CartID, "89345601", 2)
	chkA, rawA, orderA := env.checkout(t, cartA.CartID, randomID(t, "e2e-a"))
	require.Equal(t, http.StatusCreated, chkA.StatusCode, "body: %s", string(rawA))

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_, err := env.DB.Exec(ctx, `UPDATE orders SET expires_at = NOW() - INTERVAL '1 second' WHERE id = $1`, orderA.OrderID)
	require.NoError(t, err)

	stRespA, stRawA, stA := env.getOrderStatus(t, orderA.OrderID)
	require.Equal(t, http.StatusOK, stRespA.StatusCode, "body: %s", string(stRawA))
	require.Equal(t, "EXPIRED", stA.Status)

	var stockAfterExpire int
	require.NoError(t, env.DB.QueryRow(ctx, `SELECT stock FROM products WHERE barcode = '89345601'`).Scan(&stockAfterExpire))
	require.Equal(t, 50, stockAfterExpire, "expired order must leave stock completely untouched")

	// Shopper B opens Cart B for the same item and completes payment cleanly.
	cartB := env.createCart(t)
	env.addItem(t, cartB.CartID, "89345601", 2)
	chkB, rawB, orderB := env.checkout(t, cartB.CartID, randomID(t, "e2e-b"))
	require.Equal(t, http.StatusCreated, chkB.StatusCode, "body: %s", string(rawB))

	whBody, err := json.Marshal(WebhookPaymentRequest{
		OrderID:       orderB.OrderID,
		Amount:        orderB.TotalAmount,
		TransactionID: randomID(t, "TXN-RECOVER"),
	})
	require.NoError(t, err)
	whResp, whRaw := env.doJSON(t, http.MethodPost, "/webhooks/payment", whBody, map[string]string{
		"X-Signature": signWebhook(t, whBody),
	})
	require.Equal(t, http.StatusOK, whResp.StatusCode, "body: %s", string(whRaw))

	token := extractExitQRPayload(t, whRaw)
	paidAt := verifyExitQR(t, token, orderB.OrderID)
	assertExitQRMatchesDBPaidAt(t, env.DB, orderB.OrderID, paidAt)

	var finalStock int
	require.NoError(t, env.DB.QueryRow(ctx, `SELECT stock FROM products WHERE barcode = '89345601'`).Scan(&finalStock))
	require.Equal(t, 48, finalStock)
}
