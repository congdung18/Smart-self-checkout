package tests_test

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestW5_01_ListActiveExitProductsSortedByBarcode(t *testing.T) {
	env := newContractEnv(t)

	resp, raw, out := env.exitProducts(t)
	require.Equal(t, http.StatusOK, resp.StatusCode, "body: %s", string(raw))
	require.GreaterOrEqual(t, len(out.Items), 5)

	for i, item := range out.Items {
		assert.NotEmpty(t, item.Barcode)
		assert.NotEmpty(t, item.Name)
		if i > 0 {
			assert.Less(t, out.Items[i-1].Barcode, item.Barcode, "products must be sorted ascending by barcode")
		}
	}

	if env.DB != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_, err := env.DB.Exec(ctx, `UPDATE products SET is_active = FALSE WHERE barcode = '89345604'`)
		require.NoError(t, err)

		resp2, raw2, out2 := env.exitProducts(t)
		require.Equal(t, http.StatusOK, resp2.StatusCode, "body: %s", string(raw2))
		foundActive := false
		for _, item := range out2.Items {
			assert.NotEqual(t, "89345604", item.Barcode, "inactive product must be excluded from /exit-simulator/products")
			if item.Barcode == "89345601" {
				foundActive = true
			}
		}
		assert.True(t, foundActive, "active seeded product 89345601 must remain listed")
	}
}

func TestW5_02_PreviewValidExitQRIsReadOnlyAndHidesItems(t *testing.T) {
	env := newContractEnv(t)
	orderID, exitQR := env.createPaidOrderForExit(t, configuredStoreID(), map[string]int{
		"89345601": 2,
		"89345602": 1,
	})

	resp, raw, out := env.exitPreview(t, exitQR)
	require.Equal(t, http.StatusOK, resp.StatusCode, "preview body: %s", string(raw))
	require.Equal(t, orderID, out.OrderID)
	require.False(t, out.ExitExpiresAt.IsZero())
	require.True(t, out.ExitExpiresAt.After(time.Now().UTC()))

	// Preview must never reveal purchased items.
	var rawMap map[string]any
	require.NoError(t, json.Unmarshal(raw, &rawMap))
	assert.Len(t, rawMap, 2, "preview response must contain only order_id and exit_expires_at: %s", string(raw))
	assert.NotContains(t, rawMap, "items")
	assert.NotContains(t, rawMap, "order_items")
	assert.NotContains(t, rawMap, "comparison")

	// Repeated preview must succeed (does not consume QR or create DB rows).
	resp2, raw2, out2 := env.exitPreview(t, exitQR)
	require.Equal(t, http.StatusOK, resp2.StatusCode, "second preview body: %s", string(raw2))
	require.Equal(t, orderID, out2.OrderID)

	if env.DB != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		var cnt int
		require.NoError(t, env.DB.QueryRow(ctx, `SELECT COUNT(*) FROM exit_scan_attempts WHERE order_id = $1`, orderID).Scan(&cnt))
		require.Equal(t, 0, cnt, "preview must not insert exit_scan_attempts rows")
	}
}

func TestW5_03_PreviewAndStartRejectInvalidAndTamperedExitQR(t *testing.T) {
	env := newContractEnv(t)
	orderID, exitQR := env.createPaidOrderForExit(t, configuredStoreID(), map[string]int{
		"89345601": 1,
	})

	parts := strings.Split(exitQR, "|")
	require.Len(t, parts, 4)

	flippedChar := "0"
	if parts[3][0] == '0' {
		flippedChar = "1"
	}
	tamperedSigQR := "EXIT|" + parts[1] + "|" + parts[2] + "|" + flippedChar + parts[3][1:]
	paidAt, err := time.Parse(time.RFC3339, parts[2])
	require.NoError(t, err)

	nonUTCFormatted := paidAt.In(time.FixedZone("ICT", 7*3600)).Format(time.RFC3339)
	nonUTCQR := "EXIT|" + parts[1] + "|" + nonUTCFormatted + "|" + parts[3]
	mismatchedPaidAtQR := signExitQR(t, orderID, paidAt.Add(2*time.Minute))
	unknownOrderQR := signExitQR(t, "ORD-NONEXISTENT-999", time.Now().UTC())

	cases := []struct {
		name string
		qr   string
	}{
		{name: "malformed string", qr: "not-a-valid-qr"},
		{name: "wrong prefix", qr: "ENTRY|" + parts[1] + "|" + parts[2] + "|" + parts[3]},
		{name: "tampered signature", qr: tamperedSigQR},
		{name: "non-UTC timestamp", qr: nonUTCQR},
		{name: "mismatched paid_at timestamp", qr: mismatchedPaidAtQR},
		{name: "unknown order", qr: unknownOrderQR},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			pResp, pRaw, _ := env.exitPreview(t, tc.qr)
			assertExitError(t, pResp, pRaw, http.StatusUnprocessableEntity, "INVALID_EXIT_QR", false)

			sResp, sRaw, _ := env.exitStart(t, tc.qr, newUUIDv4(t))
			assertExitError(t, sResp, sRaw, http.StatusUnprocessableEntity, "INVALID_EXIT_QR", false)
		})
	}
}

func TestW5_04_PreviewAndStartRejectUnpaidAndCancelledOrders(t *testing.T) {
	env := newContractEnv(t)

	t.Run("PENDING order returns 422 ORDER_NOT_PAID", func(t *testing.T) {
		cart := env.createCart(t)
		env.addItem(t, cart.CartID, "89345601", 1)
		chkResp, chkRaw, out := env.checkout(t, cart.CartID, randomID(t, "w5-pend"))
		require.Equal(t, http.StatusCreated, chkResp.StatusCode, "body: %s", string(chkRaw))

		forgedQR := signExitQR(t, out.OrderID, time.Now().UTC())

		pResp, pRaw, _ := env.exitPreview(t, forgedQR)
		assertExitError(t, pResp, pRaw, http.StatusUnprocessableEntity, "ORDER_NOT_PAID", false)

		sResp, sRaw, _ := env.exitStart(t, forgedQR, newUUIDv4(t))
		assertExitError(t, sResp, sRaw, http.StatusUnprocessableEntity, "ORDER_NOT_PAID", false)
	})

	t.Run("CANCELLED order returns 422 ORDER_NOT_PAID", func(t *testing.T) {
		cart := env.createCart(t)
		env.addItem(t, cart.CartID, "89345602", 1)
		chkResp, chkRaw, out := env.checkout(t, cart.CartID, randomID(t, "w5-canc"))
		require.Equal(t, http.StatusCreated, chkResp.StatusCode, "body: %s", string(chkRaw))

		cancResp, cancRaw := env.doJSON(t, http.MethodPost, "/orders/"+out.OrderID+"/cancel", nil, nil)
		require.Equal(t, http.StatusOK, cancResp.StatusCode, "body: %s", string(cancRaw))

		forgedQR := signExitQR(t, out.OrderID, time.Now().UTC())

		pResp, pRaw, _ := env.exitPreview(t, forgedQR)
		assertExitError(t, pResp, pRaw, http.StatusUnprocessableEntity, "ORDER_NOT_PAID", false)

		sResp, sRaw, _ := env.exitStart(t, forgedQR, newUUIDv4(t))
		assertExitError(t, sResp, sRaw, http.StatusUnprocessableEntity, "ORDER_NOT_PAID", false)
	})
}

func TestW5_05_PreviewAndStartRejectWrongStoreID(t *testing.T) {
	env := newContractEnv(t)
	otherStore := "STORE-OTHER-99"
	if otherStore == configuredStoreID() {
		otherStore = "STORE-ALT-88"
	}

	var exitQR string
	if env.DB != nil {
		// Live backend enforces STORE_MISMATCH at checkout too, so create a valid paid
		// order under configuredStoreID() and reassign its cart's store_id in PostgreSQL.
		orderID, qr := env.createPaidOrderForExit(t, configuredStoreID(), map[string]int{
			"89345601": 1,
		})
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_, err := env.DB.Exec(ctx, `
			UPDATE carts
			SET store_id = $1
			WHERE id = (SELECT cart_id FROM orders WHERE id = $2)
		`, otherStore, orderID)
		require.NoError(t, err)
		exitQR = qr
	} else {
		_, exitQR = env.createPaidOrderForExit(t, otherStore, map[string]int{
			"89345601": 1,
		})
	}

	pResp, pRaw, _ := env.exitPreview(t, exitQR)
	assertExitError(t, pResp, pRaw, http.StatusForbidden, "STORE_MISMATCH", false)

	sResp, sRaw, _ := env.exitStart(t, exitQR, newUUIDv4(t))
	assertExitError(t, sResp, sRaw, http.StatusForbidden, "STORE_MISMATCH", false)
}

func TestW5_06_PreviewAndStartRejectExpiredExitQR(t *testing.T) {
	env := newLiveEnv(t)
	orderID, _ := env.createPaidOrderForExit(t, configuredStoreID(), map[string]int{
		"89345601": 1,
	})

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	var expiredPaidAt time.Time
	err := env.DB.QueryRow(ctx, `
		UPDATE orders
		SET paid_at = NOW() - INTERVAL '24 hours'
		WHERE id = $1
		RETURNING paid_at
	`, orderID).Scan(&expiredPaidAt)
	require.NoError(t, err)

	expiredQR := signExitQR(t, orderID, expiredPaidAt)

	pResp, pRaw, _ := env.exitPreview(t, expiredQR)
	assertExitError(t, pResp, pRaw, http.StatusGone, "EXIT_QR_EXPIRED", false)

	sResp, sRaw, _ := env.exitStart(t, expiredQR, newUUIDv4(t))
	assertExitError(t, sResp, sRaw, http.StatusGone, "EXIT_QR_EXPIRED", false)
}

func TestW5_07_FeatureFlagGatesReturn404WhenDisabled(t *testing.T) {
	if os.Getenv("WEBHOOK_HMAC_SECRET") == "" && os.Getenv("HMAC_SECRET") == "" {
		t.Setenv("WEBHOOK_HMAC_SECRET", randomHex(t, 32))
	}
	if os.Getenv("EXIT_QR_SIGNING_SECRET") == "" {
		t.Setenv("EXIT_QR_SIGNING_SECRET", randomHex(t, 32))
	}

	baseURL := strings.TrimRight(strings.TrimSpace(os.Getenv("TEST_DISABLED_API_URL")), "/")
	isLive := baseURL != ""
	if baseURL == "" {
		if os.Getenv("QA_REQUIRE_LIVE") == "1" {
			t.Fatalf("QA_REQUIRE_LIVE=1 requires TEST_DISABLED_API_URL")
		}
		opts := defaultStubOptions()
		opts.EnableExitSimulator = false
		opts.EnableDemoPayment = false
		srv := newContractStubServerWithOpts(t, opts)
		t.Cleanup(srv.Close)
		baseURL = srv.URL + "/api/v1"
	}

	env := &TestEnv{
		BaseURL: baseURL,
		Client:  &http.Client{Timeout: 10 * time.Second},
		IsLive:  isLive,
	}
	if isLive {
		if dbURL := strings.TrimSpace(os.Getenv("DATABASE_URL")); dbURL != "" {
			env.DB = connectAndResetDB(t, dbURL)
		}
	}

	// Create a real PENDING order so 404 on /pay proves the demo route is disabled (not missing order).
	cart := env.createCartForStore(t, configuredStoreID())
	env.addItem(t, cart.CartID, "89345601", 1)
	coResp, coRaw, order := env.checkout(t, cart.CartID, newUUIDv4(t))
	require.Equal(t, http.StatusCreated, coResp.StatusCode, "checkout body: %s", string(coRaw))
	defer coResp.Body.Close()

	stResp, stRaw, stOut := env.getOrderStatus(t, order.OrderID)
	require.Equal(t, http.StatusOK, stResp.StatusCode, "status body: %s", string(stRaw))
	require.Equal(t, "PENDING", stOut.Status)
	defer stResp.Body.Close()

	r1, b1, _ := env.exitProducts(t)
	assert.Equal(t, http.StatusNotFound, r1.StatusCode, "GET /exit-simulator/products: %s", string(b1))

	r2, b2, _ := env.exitPreview(t, "EXIT|"+order.OrderID+"|2026-12-18T00:00:00Z|0123456789abcdef")
	assert.Equal(t, http.StatusNotFound, r2.StatusCode, "POST /exit-simulator/preview: %s", string(b2))

	r3, b3, _ := env.exitStart(t, "EXIT|"+order.OrderID+"|2026-12-18T00:00:00Z|0123456789abcdef", newUUIDv4(t))
	assert.Equal(t, http.StatusNotFound, r3.StatusCode, "POST /exit-simulator/verify: %s", string(b3))

	r4, b4 := env.doJSON(t, http.MethodPost, "/orders/"+order.OrderID+"/pay", SimulatePayRequest{Provider: "SIMULATED"}, nil)
	assert.Equal(t, http.StatusNotFound, r4.StatusCode, "POST /orders/{id}/pay on real PENDING order: %s", string(b4))
	defer r4.Body.Close()
}
