package tests_test

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"math"
	"net/http"
	"net/url"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestP2_Edge_01_CrossOrderIdempotencyKeyConflict(t *testing.T) {
	env := newContractEnv(t)
	_, qrA := env.createPaidOrderForExit(t, configuredStoreID(), map[string]int{"89345601": 1})
	orderB, qrB := env.createPaidOrderForExit(t, configuredStoreID(), map[string]int{"89345601": 1})

	sharedKey := newUUIDv4(t)
	sRespA, sRawA, sOutA := env.exitStart(t, qrA, sharedKey)
	require.Equal(t, http.StatusOK, sRespA.StatusCode, "start A body: %s", string(sRawA))
	fRespA, fRawA, fOutA := env.exitFinish(t, sOutA.ScanToken, []string{"89345601"}, sharedKey)
	require.Equal(t, http.StatusCreated, fRespA.StatusCode, "finish A body: %s", string(fRawA))
	require.Equal(t, "MATCH", fOutA.Result)

	// Reusing sharedKey on a different order (even with identical barcode list) must return 409 IDEMPOTENCY_CONFLICT.
	sRespB, sRawB, sOutB := env.exitStart(t, qrB, sharedKey)
	require.Equal(t, http.StatusOK, sRespB.StatusCode, "start B body: %s", string(sRawB))
	fRespB, fRawB, _ := env.exitFinish(t, sOutB.ScanToken, []string{"89345601"}, sharedKey)
	assertExitError(t, fRespB, fRawB, http.StatusConflict, "IDEMPOTENCY_CONFLICT", false)

	if env.DB != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		var cnt int
		require.NoError(t, env.DB.QueryRow(ctx, `SELECT COUNT(*) FROM exit_scan_attempts WHERE order_id = $1`, orderB).Scan(&cnt))
		require.Equal(t, 0, cnt, "conflicting cross-order replay must not write an attempt for Order B")
	}
}

func TestP2_Edge_02_MismatchReplayAfterLaterMatchReturns200Not409(t *testing.T) {
	env := newContractEnv(t)
	_, exitQR := env.createPaidOrderForExit(t, configuredStoreID(), map[string]int{
		"89345601": 2,
	})

	k1 := newUUIDv4(t)
	sResp1, sRaw1, sOut1 := env.exitStart(t, exitQR, k1)
	require.Equal(t, http.StatusOK, sResp1.StatusCode, "start 1 body: %s", string(sRaw1))
	fResp1, fRaw1, fOut1 := env.exitFinish(t, sOut1.ScanToken, []string{"89345601"}, k1)
	require.Equal(t, http.StatusCreated, fResp1.StatusCode, "finish 1 body: %s", string(fRaw1))
	require.Equal(t, "MISMATCH", fOut1.Result)

	k2 := newUUIDv4(t)
	sResp2, sRaw2, sOut2 := env.exitStart(t, exitQR, k2)
	require.Equal(t, http.StatusOK, sResp2.StatusCode, "start 2 body: %s", string(sRaw2))
	fResp2, fRaw2, fOut2 := env.exitFinish(t, sOut2.ScanToken, []string{"89345601", "89345601"}, k2)
	require.Equal(t, http.StatusCreated, fResp2.StatusCode, "finish 2 body: %s", string(fRaw2))
	require.Equal(t, "MATCH", fOut2.Result)

	// Replaying k1 after a later MATCH must resolve idempotency FIRST and return 200 MISMATCH (attempt 1), NOT 409 EXIT_ALREADY_CONFIRMED.
	rResp, rRaw, rOut := env.exitFinish(t, sOut1.ScanToken, []string{"89345601"}, k1)
	require.Equal(t, http.StatusOK, rResp.StatusCode, "replay k1 body: %s", string(rRaw))
	require.Equal(t, fOut1.AttemptID, rOut.AttemptID)
	require.Equal(t, "MISMATCH", rOut.Result)
}

func TestP2_Edge_03_ReplayAfterScanDeadlineReturns200AndAlteredReturns409(t *testing.T) {
	if os.Getenv("TEST_API_URL") == "" {
		t.Setenv("EXIT_SCAN_MAX_SECONDS", "1")
	}
	env := newContractEnv(t)
	_, exitQR := env.createPaidOrderForExit(t, configuredStoreID(), map[string]int{"89345601": 1})

	k1 := newUUIDv4(t)
	sResp, sRaw, sOut := env.exitStart(t, exitQR, k1)
	require.Equal(t, http.StatusOK, sResp.StatusCode, "start body: %s", string(sRaw))

	if remaining := time.Until(sOut.FinishBy); remaining > 5*time.Second {
		if os.Getenv("QA_REQUIRE_LIVE") == "1" {
			t.Fatalf("QA_REQUIRE_LIVE=1 requires EXIT_SCAN_MAX_SECONDS<=5 (got finish_by %v away)", remaining)
		}
		t.Skipf("live server finish_by is %v away (set EXIT_SCAN_MAX_SECONDS<=5 to run)", remaining)
	}

	fResp, fRaw, fOut := env.exitFinish(t, sOut.ScanToken, []string{"89345601"}, k1)
	require.Equal(t, http.StatusCreated, fResp.StatusCode, "finish body: %s", string(fRaw))
	require.Equal(t, "MATCH", fOut.Result)

	if remaining := time.Until(sOut.FinishBy); remaining >= 0 {
		time.Sleep(remaining + 80*time.Millisecond)
	}

	// Same key + same barcodes after finish_by -> 200 replay (NOT 410 SCAN_DEADLINE_EXCEEDED).
	rResp, rRaw, rOut := env.exitFinish(t, sOut.ScanToken, []string{"89345601"}, k1)
	require.Equal(t, http.StatusOK, rResp.StatusCode, "replay after deadline body: %s", string(rRaw))
	require.Equal(t, fOut.AttemptID, rOut.AttemptID)

	// Same key + altered barcodes after finish_by -> 409 IDEMPOTENCY_CONFLICT (NOT 410 SCAN_DEADLINE_EXCEEDED).
	cResp, cRaw, _ := env.exitFinish(t, sOut.ScanToken, []string{"89345602"}, k1)
	assertExitError(t, cResp, cRaw, http.StatusConflict, "IDEMPOTENCY_CONFLICT", false)
}

func TestP2_Edge_04_Barcode64CharBoundaryAndWhitespaceNormalizedReplay(t *testing.T) {
	env := newContractEnv(t)
	_, exitQR := env.createPaidOrderForExit(t, configuredStoreID(), map[string]int{"89345601": 1})

	bc64 := strings.Repeat("Z", 64)
	key := newUUIDv4(t)
	sResp, sRaw, sOut := env.exitStart(t, exitQR, key)
	require.Equal(t, http.StatusOK, sResp.StatusCode, "start body: %s", string(sRaw))

	// Exact 64-char unknown barcode with surrounding whitespace must trim cleanly and succeed.
	fResp, fRaw, fOut := env.exitFinish(t, sOut.ScanToken, []string{"89345601", "  " + bc64 + "\t"}, key)
	require.Equal(t, http.StatusCreated, fResp.StatusCode, "finish body: %s", string(fRaw))
	require.Equal(t, "MISMATCH", fOut.Result)

	byBarcode := make(map[string]ExitComparisonRow, len(fOut.Comparison))
	for _, r := range fOut.Comparison {
		byBarcode[r.Barcode] = r
	}
	require.Contains(t, byBarcode, bc64)
	assert.Equal(t, "UNEXPECTED", byBarcode[bc64].Status)
	assert.Nil(t, byBarcode[bc64].ProductName)

	// Replay with different surrounding whitespace must normalize to the same barcodes and return 200.
	rResp, rRaw, rOut := env.exitFinish(t, sOut.ScanToken, []string{"\n89345601 ", bc64}, key)
	require.Equal(t, http.StatusOK, rResp.StatusCode, "whitespace-normalized replay body: %s", string(rRaw))
	require.Equal(t, fOut.AttemptID, rOut.AttemptID)
}

func TestP2_Edge_05_UUIDCaseInsensitivityAndDuplicateIdempotencyHeader(t *testing.T) {
	env := newContractEnv(t)
	_, exitQR := env.createPaidOrderForExit(t, configuredStoreID(), map[string]int{"89345601": 1})

	t.Run("duplicate Idempotency-Key headers return 400 INVALID_REQUEST", func(t *testing.T) {
		rawBody, err := json.Marshal(ExitVerifyStartRequest{
			Action:        "start",
			ExitQRPayload: exitQR,
		})
		require.NoError(t, err)

		req, err := http.NewRequest(http.MethodPost, env.BaseURL+"/exit-simulator/verify", bytes.NewReader(rawBody))
		require.NoError(t, err)
		req.Header.Set("Content-Type", "application/json")
		req.Header.Add("Idempotency-Key", newUUIDv4(t))
		req.Header.Add("Idempotency-Key", newUUIDv4(t))

		resp, err := env.Client.Do(req)
		require.NoError(t, err)
		defer resp.Body.Close()
		body, err := io.ReadAll(resp.Body)
		require.NoError(t, err)
		assertExitError(t, resp, body, http.StatusBadRequest, "INVALID_REQUEST", false)
	})

	t.Run("uppercase UUID v4 matches lowercase replay", func(t *testing.T) {
		lowerKey := strings.ToLower(newUUIDv4(t))
		upperKey := strings.ToUpper(lowerKey)

		sResp, sRaw, sOut := env.exitStart(t, exitQR, upperKey)
		require.Equal(t, http.StatusOK, sResp.StatusCode, "start upper key body: %s", string(sRaw))

		fResp, fRaw, fOut := env.exitFinish(t, sOut.ScanToken, []string{"89345601"}, upperKey)
		require.Equal(t, http.StatusCreated, fResp.StatusCode, "finish upper key body: %s", string(fRaw))

		rResp, rRaw, rOut := env.exitFinish(t, sOut.ScanToken, []string{"89345601"}, lowerKey)
		require.Equal(t, http.StatusOK, rResp.StatusCode, "replay lower key body: %s", string(rRaw))
		require.Equal(t, fOut.AttemptID, rOut.AttemptID)
	})
}

func TestP2_Edge_06_MalformedAndTrailingJSONReturn400(t *testing.T) {
	env := newContractEnv(t)
	_, exitQR := env.createPaidOrderForExit(t, configuredStoreID(), map[string]int{"89345601": 1})

	cases := []struct {
		name string
		path string
		body []byte
		hdrs map[string]string
	}{
		{name: "preview malformed JSON", path: "/exit-simulator/preview", body: []byte(`{"broken":`)},
		{name: "preview trailing JSON garbage", path: "/exit-simulator/preview", body: []byte(`{"exit_qr_payload":"` + exitQR + `"} trailing`)},
		{name: "preview empty object", path: "/exit-simulator/preview", body: []byte(`{}`)},
		{name: "preview whitespace qr", path: "/exit-simulator/preview", body: []byte(`{"exit_qr_payload":"   "}`)},
		{name: "verify malformed JSON", path: "/exit-simulator/verify", body: []byte(`{bad`), hdrs: map[string]string{"Idempotency-Key": newUUIDv4(t)}},
		{name: "verify trailing JSON garbage", path: "/exit-simulator/verify", body: []byte(`{"action":"start","exit_qr_payload":"` + exitQR + `"} {"extra":1}`), hdrs: map[string]string{"Idempotency-Key": newUUIDv4(t)}},
		{name: "verify empty object", path: "/exit-simulator/verify", body: []byte(`{}`), hdrs: map[string]string{"Idempotency-Key": newUUIDv4(t)}},
		{name: "verify whitespace qr on start", path: "/exit-simulator/verify", body: []byte(`{"action":"start","exit_qr_payload":"   "}`), hdrs: map[string]string{"Idempotency-Key": newUUIDv4(t)}},
		{name: "preview unknown field", path: "/exit-simulator/preview", body: []byte(`{"exit_qr_payload":"` + exitQR + `","extra":1}`)},
		{name: "verify unknown field", path: "/exit-simulator/verify", body: []byte(`{"action":"start","exit_qr_payload":"` + exitQR + `","extra":1}`), hdrs: map[string]string{"Idempotency-Key": newUUIDv4(t)}},
		{name: "verify start with scan_token", path: "/exit-simulator/verify", body: []byte(`{"action":"start","exit_qr_payload":"` + exitQR + `","scan_token":"tok"}`), hdrs: map[string]string{"Idempotency-Key": newUUIDv4(t)}},
		{name: "verify finish with exit_qr_payload", path: "/exit-simulator/verify", body: []byte(`{"action":"finish","exit_qr_payload":"` + exitQR + `","scan_token":"tok","scanned_barcodes":["89345601"]}`), hdrs: map[string]string{"Idempotency-Key": newUUIDv4(t)}},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			resp, raw := env.doJSON(t, http.MethodPost, tc.path, tc.body, tc.hdrs)
			assertExitError(t, resp, raw, http.StatusBadRequest, "INVALID_REQUEST", false)
		})
	}
}

func TestP2_Edge_07_InactivePurchasedAndInactiveUnexpectedProducts(t *testing.T) {
	env := newLiveEnv(t)

	t.Run("purchased product deactivated before exit still matches with snapshot name", func(t *testing.T) {
		_, exitQR := env.createPaidOrderForExit(t, configuredStoreID(), map[string]int{"89345601": 1})

		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_, err := env.DB.Exec(ctx, `UPDATE products SET is_active = FALSE WHERE barcode = '89345601'`)
		require.NoError(t, err)

		pResp, pRaw, _ := env.exitPreview(t, exitQR)
		require.Equal(t, http.StatusOK, pResp.StatusCode, "preview body: %s", string(pRaw))

		key := newUUIDv4(t)
		sResp, sRaw, sOut := env.exitStart(t, exitQR, key)
		require.Equal(t, http.StatusOK, sResp.StatusCode, "start body: %s", string(sRaw))

		fResp, fRaw, fOut := env.exitFinish(t, sOut.ScanToken, []string{"89345601"}, key)
		require.Equal(t, http.StatusCreated, fResp.StatusCode, "finish body: %s", string(fRaw))
		require.Equal(t, "MATCH", fOut.Result)
		require.Len(t, fOut.Comparison, 1)
		require.NotNil(t, fOut.Comparison[0].ProductName)
		assert.Equal(t, "Coca-Cola Can 330ml", *fOut.Comparison[0].ProductName)
	})

	t.Run("unexpected inactive catalog product returns catalog name instead of null", func(t *testing.T) {
		resetDatabase(t, env.DB)
		_, exitQR := env.createPaidOrderForExit(t, configuredStoreID(), map[string]int{"89345601": 1})

		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_, err := env.DB.Exec(ctx, `UPDATE products SET is_active = FALSE WHERE barcode = '89345604'`)
		require.NoError(t, err)

		key := newUUIDv4(t)
		sResp, sRaw, sOut := env.exitStart(t, exitQR, key)
		require.Equal(t, http.StatusOK, sResp.StatusCode, "start body: %s", string(sRaw))

		fResp, fRaw, fOut := env.exitFinish(t, sOut.ScanToken, []string{"89345601", "89345604"}, key)
		require.Equal(t, http.StatusCreated, fResp.StatusCode, "finish body: %s", string(fRaw))
		require.Equal(t, "MISMATCH", fOut.Result)

		byBarcode := make(map[string]ExitComparisonRow, len(fOut.Comparison))
		for _, r := range fOut.Comparison {
			byBarcode[r.Barcode] = r
		}
		require.Contains(t, byBarcode, "89345604")
		assert.Equal(t, "UNEXPECTED", byBarcode["89345604"].Status)
		require.NotNil(t, byBarcode["89345604"].ProductName)
		assert.Equal(t, "Milo UHT Milk 180ml", *byBarcode["89345604"].ProductName)
	})
}

func TestP2_Edge_08_OrderDegradedToNonPaidBeforeFinishReturns422(t *testing.T) {
	env := newLiveEnv(t)
	orderID, exitQR := env.createPaidOrderForExit(t, configuredStoreID(), map[string]int{"89345601": 1})

	key := newUUIDv4(t)
	sResp, sRaw, sOut := env.exitStart(t, exitQR, key)
	require.Equal(t, http.StatusOK, sResp.StatusCode, "start body: %s", string(sRaw))

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_, err := env.DB.Exec(ctx, `UPDATE orders SET status = 'CANCELLED' WHERE id = $1`, orderID)
	require.NoError(t, err)

	fResp, fRaw, _ := env.exitFinish(t, sOut.ScanToken, []string{"89345601"}, key)
	assertExitError(t, fResp, fRaw, http.StatusUnprocessableEntity, "ORDER_NOT_PAID", false)

	var cnt int
	require.NoError(t, env.DB.QueryRow(ctx, `SELECT COUNT(*) FROM exit_scan_attempts WHERE order_id = $1`, orderID).Scan(&cnt))
	require.Equal(t, 0, cnt)
}

func TestP2_Edge_09_StoreChangedBeforeFinishReturns403(t *testing.T) {
	env := newLiveEnv(t)
	orderID, exitQR := env.createPaidOrderForExit(t, configuredStoreID(), map[string]int{"89345601": 1})

	key := newUUIDv4(t)
	sResp, sRaw, sOut := env.exitStart(t, exitQR, key)
	require.Equal(t, http.StatusOK, sResp.StatusCode, "start body: %s", string(sRaw))

	otherStore := "STORE-OTHER-99"
	if otherStore == configuredStoreID() {
		otherStore = "STORE-ALT-88"
	}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_, err := env.DB.Exec(ctx, `
		UPDATE carts
		SET store_id = $1
		WHERE id = (SELECT cart_id FROM orders WHERE id = $2)
	`, otherStore, orderID)
	require.NoError(t, err)

	fResp, fRaw, _ := env.exitFinish(t, sOut.ScanToken, []string{"89345601"}, key)
	assertExitError(t, fResp, fRaw, http.StatusForbidden, "STORE_MISMATCH", false)

	var cnt int
	require.NoError(t, env.DB.QueryRow(ctx, `SELECT COUNT(*) FROM exit_scan_attempts WHERE order_id = $1`, orderID).Scan(&cnt))
	require.Equal(t, 0, cnt)
}

func TestP2_Edge_10_ConcurrentSameKeyConflictingBarcodesRace(t *testing.T) {
	env := newContractEnv(t)
	orderID, exitQR := env.createPaidOrderForExit(t, configuredStoreID(), map[string]int{"89345601": 2})

	key := newUUIDv4(t)
	sResp, sRaw, sOut := env.exitStart(t, exitQR, key)
	require.Equal(t, http.StatusOK, sResp.StatusCode, "start body: %s", string(sRaw))

	payloads := [][]string{
		{"89345601", "89345601"},
		{"89345601", "89345602"},
	}

	var wg sync.WaitGroup
	codes := make([]int, len(payloads))
	bodies := make([][]byte, len(payloads))
	errs := make([]error, len(payloads))
	start := make(chan struct{})

	wg.Add(len(payloads))
	for i, list := range payloads {
		i := i
		rawReq, err := json.Marshal(ExitVerifyFinishRequest{
			Action:          "finish",
			ScanToken:       sOut.ScanToken,
			ScannedBarcodes: list,
		})
		require.NoError(t, err)
		go func() {
			defer wg.Done()
			<-start
			code, b, reqErr := env.doRaw(http.MethodPost, "/exit-simulator/verify", rawReq, map[string]string{
				"Idempotency-Key": key,
			})
			codes[i] = code
			bodies[i] = b
			errs[i] = reqErr
		}()
	}
	close(start)
	wg.Wait()

	createdCount := 0
	conflictCount := 0
	for i := range payloads {
		require.NoError(t, errs[i])
		switch codes[i] {
		case http.StatusCreated:
			createdCount++
		case http.StatusConflict:
			conflictCount++
			var errResp ExitErrorResponse
			require.NoError(t, json.Unmarshal(bodies[i], &errResp))
			require.Equal(t, "IDEMPOTENCY_CONFLICT", errResp.Error)
			require.Nil(t, errResp.ConfirmedAt)
		default:
			t.Fatalf("unexpected status %d body=%s", codes[i], string(bodies[i]))
		}
	}
	require.Equal(t, 1, createdCount)
	require.Equal(t, 1, conflictCount)

	if env.DB != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		var cnt int
		require.NoError(t, env.DB.QueryRow(ctx, `SELECT COUNT(*) FROM exit_scan_attempts WHERE order_id = $1`, orderID).Scan(&cnt))
		require.Equal(t, 1, cnt)
	}
}

func TestP2_Edge_11_MismatchNeverExtendsQRExpiryAndRawQRNeverEchoed(t *testing.T) {
	env := newLiveEnv(t)
	orderID, exitQR := env.createPaidOrderForExit(t, configuredStoreID(), map[string]int{"89345601": 2})

	p1Resp, p1Raw, p1Out := env.exitPreview(t, exitQR)
	require.Equal(t, http.StatusOK, p1Resp.StatusCode, "preview 1 body: %s", string(p1Raw))
	assert.NotContains(t, string(p1Raw), exitQR, "preview must never echo raw exit_qr_payload")

	k1 := newUUIDv4(t)
	s1Resp, s1Raw, s1Out := env.exitStart(t, exitQR, k1)
	require.Equal(t, http.StatusOK, s1Resp.StatusCode, "start 1 body: %s", string(s1Raw))
	assert.NotContains(t, string(s1Raw), exitQR, "start must never echo raw exit_qr_payload")

	f1Resp, f1Raw, f1Out := env.exitFinish(t, s1Out.ScanToken, []string{"89345601"}, k1)
	require.Equal(t, http.StatusCreated, f1Resp.StatusCode, "finish 1 body: %s", string(f1Raw))
	require.Equal(t, "MISMATCH", f1Out.Result)
	assert.NotContains(t, string(f1Raw), exitQR, "finish must never echo raw exit_qr_payload")

	// Second preview after MISMATCH must return the exact same exit_expires_at (never extended).
	p2Resp, p2Raw, p2Out := env.exitPreview(t, exitQR)
	require.Equal(t, http.StatusOK, p2Resp.StatusCode, "preview 2 body: %s", string(p2Raw))
	require.True(t, p1Out.ExitExpiresAt.Equal(p2Out.ExitExpiresAt), "MISMATCH must never extend exit_expires_at")

	// Expire QR past EXIT_QR_TTL: new start is blocked with 410, while replay of the MISMATCH finish returns 200.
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
	s2Resp, s2Raw, _ := env.exitStart(t, expiredQR, newUUIDv4(t))
	assertExitError(t, s2Resp, s2Raw, http.StatusGone, "EXIT_QR_EXPIRED", false)
	assert.NotContains(t, string(s2Raw), expiredQR, "error response must never echo raw exit_qr_payload")

	rResp, rRaw, rOut := env.exitFinish(t, s1Out.ScanToken, []string{"89345601"}, k1)
	require.Equal(t, http.StatusOK, rResp.StatusCode, "replay mismatch after QR expiry body: %s", string(rRaw))
	require.Equal(t, f1Out.AttemptID, rOut.AttemptID)
	require.Equal(t, "MISMATCH", rOut.Result)
}

func TestP2_Edge_12_FinishRejectsExitQRInScannedBarcodesWithoutEcho(t *testing.T) {
	env := newContractEnv(t)
	order1, qr1 := env.createPaidOrderForExit(t, configuredStoreID(), map[string]int{"89345601": 1})
	_, qr2 := env.createPaidOrderForExit(t, configuredStoreID(), map[string]int{"89345601": 1})

	key1 := newUUIDv4(t)
	s1Resp, s1Raw, s1Out := env.exitStart(t, qr1, key1)
	require.Equal(t, http.StatusOK, s1Resp.StatusCode, "start 1 body: %s", string(s1Raw))

	for _, tc := range []struct {
		name     string
		barcodes []string
		secretQR string
	}{
		{"own_qr", []string{"89345601", qr1}, qr1},
		{"other_qr_with_whitespace", []string{"89345601", " \t" + qr2 + "\n"}, qr2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			resp, raw, _ := env.exitFinish(t, s1Out.ScanToken, tc.barcodes, key1)
			assertExitError(t, resp, raw, http.StatusBadRequest, "INVALID_REQUEST", false)
			assert.NotContains(t, string(raw), tc.secretQR, "finish error must never echo exit QR")

			if env.DB != nil {
				ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
				defer cancel()
				var cnt int
				require.NoError(t, env.DB.QueryRow(ctx, `SELECT COUNT(*) FROM exit_scan_attempts WHERE order_id = $1`, order1).Scan(&cnt))
				require.Equal(t, 0, cnt, "rejected finish must write 0 attempt rows")
			}
		})
	}

	// Ordinary pipe-containing barcodes must remain allowed.
	pipeKey := newUUIDv4(t)
	spResp, spRaw, spOut := env.exitStart(t, qr1, pipeKey)
	require.Equal(t, http.StatusOK, spResp.StatusCode, "start pipe body: %s", string(spRaw))
	fpResp, fpRaw, fpOut := env.exitFinish(t, spOut.ScanToken, []string{"89345601", "EXIT|SKU-01", "EXIT|A|B|C"}, pipeKey)
	require.Equal(t, http.StatusCreated, fpResp.StatusCode, "ordinary pipe barcodes body: %s", string(fpRaw))
	require.Equal(t, "MISMATCH", fpOut.Result)
	unexpected := make(map[string]string)
	for _, row := range fpOut.Comparison {
		unexpected[row.Barcode] = row.Status
	}
	assert.Equal(t, "UNEXPECTED", unexpected["EXIT|SKU-01"])
	assert.Equal(t, "UNEXPECTED", unexpected["EXIT|A|B|C"])

	// A clean follow-up scan must still confirm MATCH.
	cleanKey := newUUIDv4(t)
	scResp, scRaw, scOut := env.exitStart(t, qr1, cleanKey)
	require.Equal(t, http.StatusOK, scResp.StatusCode, "start clean body: %s", string(scRaw))
	fcResp, fcRaw, fcOut := env.exitFinish(t, scOut.ScanToken, []string{"89345601"}, cleanKey)
	require.Equal(t, http.StatusCreated, fcResp.StatusCode, "finish clean body: %s", string(fcRaw))
	require.Equal(t, "MATCH", fcOut.Result)
}

func TestP2_Edge_13_ReservedExitQRBarcodeBlockedInCatalogCartAndCheckout(t *testing.T) {
	env := newContractEnv(t)
	reservedQR := signExitQR(t, "ORD-RESERVED-01", time.Now().UTC())
	ordinaryPipe := "EXIT|SKU-ORDINARY-01"
	cart := env.createCartForStore(t, configuredStoreID())

	// Adding a reserved Exit QR-shaped barcode (with surrounding whitespace) must return 400 without echoing it.
	addResp, addRaw := env.doJSON(t, http.MethodPost, "/carts/"+cart.CartID+"/items", AddItemRequest{
		Barcode:  " " + reservedQR + " ",
		Quantity: 1,
	}, nil)
	defer addResp.Body.Close()
	require.Equal(t, http.StatusBadRequest, addResp.StatusCode, "add reserved barcode body: %s", string(addRaw))
	assert.NotContains(t, string(addRaw), reservedQR, "cart add error must never echo exit QR")

	if env.DB == nil {
		return
	}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	for _, code := range []string{reservedQR, ordinaryPipe} {
		_, err := env.DB.Exec(ctx, `
			INSERT INTO products (barcode, name, price, stock, is_active)
			VALUES ($1, 'Reserved Test Product', 5000, 5, TRUE)
		`, code)
		require.NoError(t, err)
	}

	// GET /exit-simulator/products must exclude the reserved QR-shaped barcode while keeping ordinary pipe barcodes.
	prodResp, prodRaw, prodOut := env.exitProducts(t)
	require.Equal(t, http.StatusOK, prodResp.StatusCode, "exit products body: %s", string(prodRaw))
	var sawReserved, sawOrdinary bool
	for _, item := range prodOut.Items {
		if item.Barcode == reservedQR {
			sawReserved = true
		}
		if item.Barcode == ordinaryPipe {
			sawOrdinary = true
		}
	}
	assert.False(t, sawReserved, "exit products must exclude reserved exit QR-shaped barcodes")
	assert.True(t, sawOrdinary, "exit products must include ordinary pipe-containing barcodes")

	// Even when present in products table, adding reservedQR via API must still fail with 400 without echo.
	addResp2, addRaw2 := env.doJSON(t, http.MethodPost, "/carts/"+cart.CartID+"/items", AddItemRequest{
		Barcode:  reservedQR,
		Quantity: 1,
	}, nil)
	defer addResp2.Body.Close()
	require.Equal(t, http.StatusBadRequest, addResp2.StatusCode, "add seeded reserved barcode body: %s", string(addRaw2))
	assert.NotContains(t, string(addRaw2), reservedQR, "cart add error must never echo exit QR")

	// Simulate a legacy cart holding a normal item plus the reserved barcode.
	env.addItem(t, cart.CartID, "89345601", 1)
	_, err := env.DB.Exec(ctx, `INSERT INTO cart_items (cart_id, barcode, quantity) VALUES ($1, $2, 1)`, cart.CartID, reservedQR)
	require.NoError(t, err)

	// PATCH with quantity > 0 must reject reserved barcode with 400 without echoing it.
	patchResp, patchRaw := env.doJSON(t, http.MethodPatch, "/carts/"+cart.CartID+"/items/"+url.PathEscape(reservedQR), map[string]int{
		"quantity": 2,
	}, nil)
	defer patchResp.Body.Close()
	require.Equal(t, http.StatusBadRequest, patchResp.StatusCode, "patch reserved barcode body: %s", string(patchRaw))
	assert.NotContains(t, string(patchRaw), reservedQR, "cart patch error must never echo exit QR")

	// Checkout must reject the cart with 400, keep it ACTIVE, and create 0 orders.
	idempKey := newUUIDv4(t)
	coResp, coRaw := env.doJSON(t, http.MethodPost, "/orders/checkout", CheckoutRequest{CartID: cart.CartID}, map[string]string{
		"Idempotency-Key": idempKey,
	})
	defer coResp.Body.Close()
	require.Equal(t, http.StatusBadRequest, coResp.StatusCode, "checkout reserved barcode body: %s", string(coRaw))
	var cartStatus string
	var orderCount int
	require.NoError(t, env.DB.QueryRow(ctx, `SELECT status, (SELECT COUNT(*) FROM orders WHERE cart_id = $1) FROM carts WHERE id = $1`, cart.CartID).Scan(&cartStatus, &orderCount))
	require.Equal(t, "ACTIVE", cartStatus)
	require.Equal(t, 0, orderCount)

	// Removing reservedQR and adding ordinaryPipe lets checkout succeed with the same Idempotency-Key.
	delResp, delRaw := env.doJSON(t, http.MethodDelete, "/carts/"+cart.CartID+"/items/"+url.PathEscape(reservedQR), nil, nil)
	defer delResp.Body.Close()
	require.Equal(t, http.StatusOK, delResp.StatusCode, "delete reserved barcode body: %s", string(delRaw))

	env.addItem(t, cart.CartID, ordinaryPipe, 1)

	coResp2, coRaw2 := env.doJSON(t, http.MethodPost, "/orders/checkout", CheckoutRequest{CartID: cart.CartID}, map[string]string{
		"Idempotency-Key": idempKey,
	})
	defer coResp2.Body.Close()
	require.Equal(t, http.StatusCreated, coResp2.StatusCode, "checkout after removing reserved barcode body: %s", string(coRaw2))
	var out CheckoutResponse
	require.NoError(t, json.Unmarshal(coRaw2, &out))
	require.Equal(t, "PENDING", out.Status)
}

func TestP2_Edge_14_PatchCartItemRequiresExplicitQuantity(t *testing.T) {
	env := newContractEnv(t)
	cart := env.createCartForStore(t, configuredStoreID())
	env.addItem(t, cart.CartID, "89345601", 2)

	for _, body := range []string{"{}", `{"quantity":null}`, `{"other":1}`, "null"} {
		t.Run(body, func(t *testing.T) {
			resp, raw := env.doJSON(t, http.MethodPatch, "/carts/"+cart.CartID+"/items/89345601", []byte(body), nil)
			defer resp.Body.Close()
			require.Equal(t, http.StatusBadRequest, resp.StatusCode, "body=%s resp=%s", body, string(raw))
		})
	}

	if env.DB != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		var qty int
		require.NoError(t, env.DB.QueryRow(ctx, `SELECT quantity FROM cart_items WHERE cart_id = $1 AND barcode = '89345601'`, cart.CartID).Scan(&qty))
		require.Equal(t, 2, qty, "invalid PATCH must not mutate cart_items")
	}

	// Confirm the item is still present and unchanged via valid PATCH.
	okResp, okRaw := env.doJSON(t, http.MethodPatch, "/carts/"+cart.CartID+"/items/89345601", map[string]int{"quantity": 2}, nil)
	defer okResp.Body.Close()
	require.Equal(t, http.StatusOK, okResp.StatusCode, "valid patch body: %s", string(okRaw))
	var summary CartResponse
	require.NoError(t, json.Unmarshal(okRaw, &summary))
	require.Len(t, summary.Items, 1)
	require.Equal(t, 2, summary.Items[0].Quantity)
}

func TestP2_Edge_15_CheckoutRejectsPriceDriftOverflowWhileKeepingCartRecoverable(t *testing.T) {
	env := newLiveEnv(t)

	t.Run("price_drift_and_recovery", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		const barcode = "P2-OVERFLOW-01"
		_, err := env.DB.Exec(ctx, `
			INSERT INTO products (barcode, name, price, stock, is_active)
			VALUES ($1, 'Overflow Test Product', 1000, 10, TRUE)
		`, barcode)
		require.NoError(t, err)

		cart := env.createCartForStore(t, configuredStoreID())
		env.addItem(t, cart.CartID, barcode, 4)

		// Raise price so 4 * 750,000,000 = 3,000,000,000 > math.MaxInt32.
		_, err = env.DB.Exec(ctx, `UPDATE products SET price = 750000000 WHERE barcode = $1`, barcode)
		require.NoError(t, err)

		key := newUUIDv4(t)
		coResp, coRaw := env.doJSON(t, http.MethodPost, "/orders/checkout", CheckoutRequest{CartID: cart.CartID}, map[string]string{
			"Idempotency-Key": key,
		})
		defer coResp.Body.Close()
		require.Equal(t, http.StatusBadRequest, coResp.StatusCode, "overflow checkout body: %s", string(coRaw))

		var cartStatus string
		var orderCount int
		require.NoError(t, env.DB.QueryRow(ctx, `SELECT status, (SELECT COUNT(*) FROM orders WHERE cart_id = $1) FROM carts WHERE id = $1`, cart.CartID).Scan(&cartStatus, &orderCount))
		require.Equal(t, "ACTIVE", cartStatus)
		require.Equal(t, 0, orderCount)

		// Decrement from 4 to 3 (2,250,000,000 still > math.MaxInt32): BIGINT cart read must succeed.
		p1Resp, p1Raw := env.doJSON(t, http.MethodPatch, "/carts/"+cart.CartID+"/items/"+barcode, map[string]int{"quantity": 3}, nil)
		defer p1Resp.Body.Close()
		require.Equal(t, http.StatusOK, p1Resp.StatusCode, "reduce to 3 body: %s", string(p1Raw))
		var s1 CartResponse
		require.NoError(t, json.Unmarshal(p1Raw, &s1))
		require.Equal(t, 2250000000, s1.TotalAmount)

		// Checkout with same Idempotency-Key must still fail with 400 and keep cart ACTIVE.
		coResp2, coRaw2 := env.doJSON(t, http.MethodPost, "/orders/checkout", CheckoutRequest{CartID: cart.CartID}, map[string]string{
			"Idempotency-Key": key,
		})
		defer coResp2.Body.Close()
		require.Equal(t, http.StatusBadRequest, coResp2.StatusCode, "still overflow checkout body: %s", string(coRaw2))
		require.NoError(t, env.DB.QueryRow(ctx, `SELECT status, (SELECT COUNT(*) FROM orders WHERE cart_id = $1) FROM carts WHERE id = $1`, cart.CartID).Scan(&cartStatus, &orderCount))
		require.Equal(t, "ACTIVE", cartStatus)
		require.Equal(t, 0, orderCount)

		// Reduce to 1 (750,000,000 <= math.MaxInt32) and checkout with the same Idempotency-Key.
		p2Resp, p2Raw := env.doJSON(t, http.MethodPatch, "/carts/"+cart.CartID+"/items/"+barcode, map[string]int{"quantity": 1}, nil)
		defer p2Resp.Body.Close()
		require.Equal(t, http.StatusOK, p2Resp.StatusCode, "reduce to 1 body: %s", string(p2Raw))
		var s2 CartResponse
		require.NoError(t, json.Unmarshal(p2Raw, &s2))
		require.Equal(t, 750000000, s2.TotalAmount)

		coResp3, coRaw3 := env.doJSON(t, http.MethodPost, "/orders/checkout", CheckoutRequest{CartID: cart.CartID}, map[string]string{
			"Idempotency-Key": key,
		})
		defer coResp3.Body.Close()
		require.Equal(t, http.StatusCreated, coResp3.StatusCode, "recovered checkout body: %s", string(coRaw3))
		var out CheckoutResponse
		require.NoError(t, json.Unmarshal(coRaw3, &out))
		require.Equal(t, 750000000, out.TotalAmount)
	})

	t.Run("exact_max_int32_boundary", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		const barcode = "P2-MAXINT32-01"
		_, err := env.DB.Exec(ctx, `
			INSERT INTO products (barcode, name, price, stock, is_active)
			VALUES ($1, 'MaxInt32 Test Product', $2, 2, TRUE)
		`, barcode, math.MaxInt32)
		require.NoError(t, err)

		cart := env.createCartForStore(t, configuredStoreID())
		env.addItem(t, cart.CartID, barcode, 1)

		coResp, coRaw := env.doJSON(t, http.MethodPost, "/orders/checkout", CheckoutRequest{CartID: cart.CartID}, map[string]string{
			"Idempotency-Key": newUUIDv4(t),
		})
		defer coResp.Body.Close()
		require.Equal(t, http.StatusCreated, coResp.StatusCode, "exact max int32 checkout body: %s", string(coRaw))
		var out CheckoutResponse
		require.NoError(t, json.Unmarshal(coRaw, &out))
		require.Equal(t, math.MaxInt32, out.TotalAmount)
	})
}
