package tests_test

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestW4_01_LazyTTLExpirationOnStatusPoll(t *testing.T) {
	env := newLiveEnv(t)
	cart := env.createCart(t)
	env.addItem(t, cart.CartID, "89345601", 2)

	chkResp, chkRaw, out := env.checkout(t, cart.CartID, randomID(t, "idemp"))
	require.Equal(t, http.StatusCreated, chkResp.StatusCode, "body: %s", string(chkRaw))

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	// Backdate expires_at by 1s instead of sleeping 5 minutes.
	_, err := env.DB.Exec(ctx, `UPDATE orders SET expires_at = NOW() - INTERVAL '1 second' WHERE id = $1`, out.OrderID)
	require.NoError(t, err)

	stResp, stRaw, st := env.getOrderStatus(t, out.OrderID)
	require.Equal(t, http.StatusOK, stResp.StatusCode, "body: %s", string(stRaw))
	require.Equal(t, "EXPIRED", st.Status)
	require.Nil(t, st.Receipt)

	var dbStatus string
	var stock int
	require.NoError(t, env.DB.QueryRow(ctx, `SELECT status::text FROM orders WHERE id = $1`, out.OrderID).Scan(&dbStatus))
	require.Equal(t, "EXPIRED", dbStatus)
	require.NoError(t, env.DB.QueryRow(ctx, `SELECT stock FROM products WHERE barcode = '89345601'`).Scan(&stock))
	require.Equal(t, 50, stock)
}

func TestW4_02_LateWebhookOnExpiredOrderReturns410(t *testing.T) {
	env := newLiveEnv(t)
	cart := env.createCart(t)
	env.addItem(t, cart.CartID, "89345601", 2)

	chkResp, chkRaw, out := env.checkout(t, cart.CartID, randomID(t, "idemp"))
	require.Equal(t, http.StatusCreated, chkResp.StatusCode, "body: %s", string(chkRaw))

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_, err := env.DB.Exec(ctx, `UPDATE orders SET expires_at = NOW() - INTERVAL '1 second' WHERE id = $1`, out.OrderID)
	require.NoError(t, err)

	whBody, err := json.Marshal(WebhookPaymentRequest{
		OrderID:       out.OrderID,
		Amount:        out.TotalAmount,
		TransactionID: randomID(t, "TXN-LATE"),
	})
	require.NoError(t, err)

	whResp, whRaw := env.doJSON(t, http.MethodPost, "/webhooks/payment", whBody, map[string]string{
		"X-Signature": signWebhook(t, whBody),
	})
	require.Equal(t, http.StatusGone, whResp.StatusCode, "body: %s", string(whRaw))

	var stock int
	require.NoError(t, env.DB.QueryRow(ctx, `SELECT stock FROM products WHERE barcode = '89345601'`).Scan(&stock))
	require.Equal(t, 50, stock)
}

func TestW4_03_ExplicitOrderCancel(t *testing.T) {
	env := newContractEnv(t)
	cart := env.createCart(t)
	env.addItem(t, cart.CartID, "89345601", 2)

	chkResp, chkRaw, out := env.checkout(t, cart.CartID, randomID(t, "idemp"))
	require.Equal(t, http.StatusCreated, chkResp.StatusCode, "body: %s", string(chkRaw))

	cancelResp, cancelRaw := env.doJSON(t, http.MethodPost, "/orders/"+out.OrderID+"/cancel", nil, nil)
	require.Equal(t, http.StatusOK, cancelResp.StatusCode, "body: %s", string(cancelRaw))

	var body map[string]string
	require.NoError(t, json.Unmarshal(cancelRaw, &body))
	require.Equal(t, "CANCELLED", body["status"])

	stResp, stRaw, st := env.getOrderStatus(t, out.OrderID)
	require.Equal(t, http.StatusOK, stResp.StatusCode, "body: %s", string(stRaw))
	require.Equal(t, "CANCELLED", st.Status)

	if env.DB != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		var dbStatus string
		var stock int
		require.NoError(t, env.DB.QueryRow(ctx, `SELECT status::text FROM orders WHERE id = $1`, out.OrderID).Scan(&dbStatus))
		require.Equal(t, "CANCELLED", dbStatus)
		require.NoError(t, env.DB.QueryRow(ctx, `SELECT stock FROM products WHERE barcode = '89345601'`).Scan(&stock))
		require.Equal(t, 50, stock)
	}
}

func TestW4_04_WebhookOnCancelledOrderReturns409(t *testing.T) {
	env := newContractEnv(t)
	cart := env.createCart(t)
	env.addItem(t, cart.CartID, "89345601", 2)

	chkResp, chkRaw, out := env.checkout(t, cart.CartID, randomID(t, "idemp"))
	require.Equal(t, http.StatusCreated, chkResp.StatusCode, "body: %s", string(chkRaw))

	cancelResp, cancelRaw := env.doJSON(t, http.MethodPost, "/orders/"+out.OrderID+"/cancel", nil, nil)
	require.Equal(t, http.StatusOK, cancelResp.StatusCode, "body: %s", string(cancelRaw))

	whBody, err := json.Marshal(WebhookPaymentRequest{
		OrderID:       out.OrderID,
		Amount:        out.TotalAmount,
		TransactionID: randomID(t, "TXN-CANCELLED"),
	})
	require.NoError(t, err)

	whResp, whRaw := env.doJSON(t, http.MethodPost, "/webhooks/payment", whBody, map[string]string{
		"X-Signature": signWebhook(t, whBody),
	})
	require.Equal(t, http.StatusConflict, whResp.StatusCode, "cancelled order webhook must return 409 Conflict; body: %s", string(whRaw))

	stResp, stRaw, st := env.getOrderStatus(t, out.OrderID)
	require.Equal(t, http.StatusOK, stResp.StatusCode, "body: %s", string(stRaw))
	require.Equal(t, "CANCELLED", st.Status)
}

func TestW4_04_LiveDB_CancelledWebhookPreservesStock(t *testing.T) {
	env := newLiveEnv(t)
	cart := env.createCart(t)
	env.addItem(t, cart.CartID, "89345601", 2)

	chkResp, chkRaw, out := env.checkout(t, cart.CartID, randomID(t, "idemp"))
	require.Equal(t, http.StatusCreated, chkResp.StatusCode, "body: %s", string(chkRaw))

	cancelResp, cancelRaw := env.doJSON(t, http.MethodPost, "/orders/"+out.OrderID+"/cancel", nil, nil)
	require.Equal(t, http.StatusOK, cancelResp.StatusCode, "body: %s", string(cancelRaw))

	whBody, err := json.Marshal(WebhookPaymentRequest{
		OrderID:       out.OrderID,
		Amount:        out.TotalAmount,
		TransactionID: randomID(t, "TXN-CANCELLED-DB"),
	})
	require.NoError(t, err)

	whResp, whRaw := env.doJSON(t, http.MethodPost, "/webhooks/payment", whBody, map[string]string{
		"X-Signature": signWebhook(t, whBody),
	})
	require.Equal(t, http.StatusConflict, whResp.StatusCode, "body: %s", string(whRaw))

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	var dbStatus string
	var stock int
	require.NoError(t, env.DB.QueryRow(ctx, `SELECT status::text FROM orders WHERE id = $1`, out.OrderID).Scan(&dbStatus))
	require.Equal(t, "CANCELLED", dbStatus)
	require.NoError(t, env.DB.QueryRow(ctx, `SELECT stock FROM products WHERE barcode = '89345601'`).Scan(&stock))
	require.Equal(t, 50, stock)
}
