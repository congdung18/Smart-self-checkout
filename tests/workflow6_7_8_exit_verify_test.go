package tests_test

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestW6_01_StartReturnsScanTokenAndFinishByWithoutDBWrite(t *testing.T) {
	env := newContractEnv(t)
	orderID, exitQR := env.createPaidOrderForExit(t, configuredStoreID(), map[string]int{
		"89345601": 1,
	})

	pResp, pRaw, _ := env.exitPreview(t, exitQR)
	require.Equal(t, http.StatusOK, pResp.StatusCode, "preview body: %s", string(pRaw))

	sResp, sRaw, sOut := env.exitStart(t, exitQR, newUUIDv4(t))
	require.Equal(t, http.StatusOK, sResp.StatusCode, "start body: %s", string(sRaw))
	require.NotEmpty(t, sOut.ScanToken)
	require.False(t, sOut.FinishBy.IsZero())
	require.True(t, sOut.FinishBy.After(time.Now().UTC()))

	if env.DB != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		var cnt int
		require.NoError(t, env.DB.QueryRow(ctx, `SELECT COUNT(*) FROM exit_scan_attempts WHERE order_id = $1`, orderID).Scan(&cnt))
		require.Equal(t, 0, cnt, "action=start must not write exit_scan_attempts rows")
	}
}

func TestW6_02_VerifyValidationErrorsReturn400(t *testing.T) {
	env := newContractEnv(t)
	_, exitQR := env.createPaidOrderForExit(t, configuredStoreID(), map[string]int{
		"89345601": 1,
	})

	validKey := newUUIDv4(t)
	sResp, sRaw, sOut := env.exitStart(t, exitQR, validKey)
	require.Equal(t, http.StatusOK, sResp.StatusCode, "start body: %s", string(sRaw))

	t.Run("missing or non-UUID-v4 Idempotency-Key", func(t *testing.T) {
		for _, badKey := range []string{"", "not-a-uuid", "12345678-1234-1234-1234-123456789012"} {
			r, b, _ := env.exitStart(t, exitQR, badKey)
			assertExitError(t, r, b, http.StatusBadRequest, "INVALID_REQUEST", false)
		}
	})

	t.Run("unsupported action", func(t *testing.T) {
		r, b := env.doJSON(t, http.MethodPost, "/exit-simulator/verify", map[string]any{
			"action":          "pause",
			"exit_qr_payload": exitQR,
		}, map[string]string{"Idempotency-Key": newUUIDv4(t)})
		assertExitError(t, r, b, http.StatusBadRequest, "INVALID_REQUEST", false)
	})

	t.Run("invalid scanned_barcodes", func(t *testing.T) {
		for _, barcodes := range [][]string{
			{},
			{"   "},
			{strings.Repeat("B", 65)},
		} {
			r, b, _ := env.exitFinish(t, sOut.ScanToken, barcodes, validKey)
			assertExitError(t, r, b, http.StatusBadRequest, "INVALID_REQUEST", false)
		}
	})

	t.Run("malformed, tampered, or key-mismatched scan_token", func(t *testing.T) {
		r1, b1, _ := env.exitFinish(t, "invalid-token", []string{"89345601"}, validKey)
		assertExitError(t, r1, b1, http.StatusBadRequest, "INVALID_REQUEST", false)

		tampered := sOut.ScanToken[:len(sOut.ScanToken)-1] + "0"
		if strings.HasSuffix(sOut.ScanToken, "0") {
			tampered = sOut.ScanToken[:len(sOut.ScanToken)-1] + "1"
		}
		r2, b2, _ := env.exitFinish(t, tampered, []string{"89345601"}, validKey)
		assertExitError(t, r2, b2, http.StatusBadRequest, "INVALID_REQUEST", false)

		otherKey := newUUIDv4(t)
		r3, b3, _ := env.exitFinish(t, sOut.ScanToken, []string{"89345601"}, otherKey)
		assertExitError(t, r3, b3, http.StatusBadRequest, "INVALID_REQUEST", false)
	})
}

func TestW7_01_FinishMatchSingleAndMultiItemTrimmedBarcodes(t *testing.T) {
	env := newContractEnv(t)
	orderID, exitQR := env.createPaidOrderForExit(t, configuredStoreID(), map[string]int{
		"89345601": 2,
		"89345602": 1,
	})

	key := newUUIDv4(t)
	sResp, sRaw, sOut := env.exitStart(t, exitQR, key)
	require.Equal(t, http.StatusOK, sResp.StatusCode, "start body: %s", string(sRaw))

	// Send trimmed-whitespace barcodes in reverse/interleaved order.
	fResp, fRaw, fOut := env.exitFinish(t, sOut.ScanToken, []string{"  89345602 ", "89345601", "\t89345601\n"}, key)
	require.Equal(t, http.StatusCreated, fResp.StatusCode, "finish body: %s", string(fRaw))
	require.True(t, uuidV4Regex.MatchString(fOut.AttemptID), "expected UUID attempt_id, got %q", fOut.AttemptID)
	require.Equal(t, orderID, fOut.OrderID)
	require.False(t, fOut.CheckedAt.IsZero())
	require.Equal(t, "MATCH", fOut.Result)
	require.Len(t, fOut.Comparison, 2)

	byBarcode := make(map[string]ExitComparisonRow, len(fOut.Comparison))
	for _, row := range fOut.Comparison {
		byBarcode[row.Barcode] = row
	}
	assert.Equal(t, ExitComparisonRow{
		Barcode:     "89345601",
		ProductName: byBarcode["89345601"].ProductName,
		Expected:    2,
		Scanned:     2,
		Delta:       0,
		Status:      "MATCH",
	}, byBarcode["89345601"])
	assert.Equal(t, ExitComparisonRow{
		Barcode:     "89345602",
		ProductName: byBarcode["89345602"].ProductName,
		Expected:    1,
		Scanned:     1,
		Delta:       0,
		Status:      "MATCH",
	}, byBarcode["89345602"])
}

func TestW7_02_ComparisonFrozenSnapshotCatalogAndUnknownNames(t *testing.T) {
	env := newLiveEnv(t)
	_, exitQR := env.createPaidOrderForExit(t, configuredStoreID(), map[string]int{
		"89345601": 1,
	})

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_, err := env.DB.Exec(ctx, `UPDATE products SET name = 'Mutated Soda Name' WHERE barcode = '89345601'`)
	require.NoError(t, err)

	key := newUUIDv4(t)
	sResp, sRaw, sOut := env.exitStart(t, exitQR, key)
	require.Equal(t, http.StatusOK, sResp.StatusCode, "start body: %s", string(sRaw))

	fResp, fRaw, fOut := env.exitFinish(t, sOut.ScanToken, []string{"89345601", "89345602", "99999999"}, key)
	require.Equal(t, http.StatusCreated, fResp.StatusCode, "finish body: %s", string(fRaw))
	require.Equal(t, "MISMATCH", fOut.Result)
	require.Len(t, fOut.Comparison, 3)

	byBarcode := make(map[string]ExitComparisonRow, 3)
	for _, row := range fOut.Comparison {
		byBarcode[row.Barcode] = row
	}

	require.NotNil(t, byBarcode["89345601"].ProductName)
	assert.Equal(t, "Coca-Cola Can 330ml", *byBarcode["89345601"].ProductName, "purchased item must use frozen order_items snapshot name")
	assert.Equal(t, "MATCH", byBarcode["89345601"].Status)

	require.NotNil(t, byBarcode["89345602"].ProductName)
	assert.Equal(t, "Aquafina Water 500ml", *byBarcode["89345602"].ProductName, "unexpected catalog item must use products.name")
	assert.Equal(t, "UNEXPECTED", byBarcode["89345602"].Status)
	assert.Equal(t, 1, byBarcode["89345602"].Delta)

	assert.Nil(t, byBarcode["99999999"].ProductName, "unknown barcode must return null product_name")
	assert.Equal(t, "UNEXPECTED", byBarcode["99999999"].Status)
	assert.Equal(t, 1, byBarcode["99999999"].Delta)
}

func TestW7_03_EqualTotalUnitsDifferentBarcodesIsMismatch(t *testing.T) {
	env := newContractEnv(t)
	_, exitQR := env.createPaidOrderForExit(t, configuredStoreID(), map[string]int{
		"89345601": 2,
	})

	key := newUUIDv4(t)
	sResp, sRaw, sOut := env.exitStart(t, exitQR, key)
	require.Equal(t, http.StatusOK, sResp.StatusCode, "start body: %s", string(sRaw))

	// Total units = 2, but barcodes differ (A x1 + B x1 instead of A x2).
	fResp, fRaw, fOut := env.exitFinish(t, sOut.ScanToken, []string{"89345601", "89345602"}, key)
	require.Equal(t, http.StatusCreated, fResp.StatusCode, "finish body: %s", string(fRaw))
	require.Equal(t, "MISMATCH", fOut.Result)

	byBarcode := make(map[string]ExitComparisonRow, len(fOut.Comparison))
	for _, row := range fOut.Comparison {
		byBarcode[row.Barcode] = row
	}
	assert.Equal(t, "MISSING", byBarcode["89345601"].Status)
	assert.Equal(t, -1, byBarcode["89345601"].Delta)
	assert.Equal(t, "UNEXPECTED", byBarcode["89345602"].Status)
	assert.Equal(t, 1, byBarcode["89345602"].Delta)
}

func TestW8_01_MultipleMismatchesAllowedBeforeFinalMatch(t *testing.T) {
	env := newContractEnv(t)
	_, exitQR := env.createPaidOrderForExit(t, configuredStoreID(), map[string]int{
		"89345601": 2,
		"89345602": 1,
	})

	// Attempt 1: MISSING 89345601
	k1 := newUUIDv4(t)
	_, _, s1 := env.exitStart(t, exitQR, k1)
	r1, b1, out1 := env.exitFinish(t, s1.ScanToken, []string{"89345601", "89345602"}, k1)
	require.Equal(t, http.StatusCreated, r1.StatusCode, "attempt 1 body: %s", string(b1))
	require.Equal(t, "MISMATCH", out1.Result)

	// Attempt 2: EXCESS 89345601
	k2 := newUUIDv4(t)
	_, _, s2 := env.exitStart(t, exitQR, k2)
	r2, b2, out2 := env.exitFinish(t, s2.ScanToken, []string{"89345601", "89345601", "89345601", "89345602"}, k2)
	require.Equal(t, http.StatusCreated, r2.StatusCode, "attempt 2 body: %s", string(b2))
	require.Equal(t, "MISMATCH", out2.Result)

	// Attempt 3: Corrected batch -> MATCH
	k3 := newUUIDv4(t)
	_, _, s3 := env.exitStart(t, exitQR, k3)
	r3, b3, out3 := env.exitFinish(t, s3.ScanToken, []string{"89345602", "89345601", "89345601"}, k3)
	require.Equal(t, http.StatusCreated, r3.StatusCode, "attempt 3 body: %s", string(b3))
	require.Equal(t, "MATCH", out3.Result)

	// Reusing QR on preview and start must return 409 EXIT_ALREADY_CONFIRMED with confirmed_at.
	pResp, pRaw, _ := env.exitPreview(t, exitQR)
	assertExitError(t, pResp, pRaw, http.StatusConflict, "EXIT_ALREADY_CONFIRMED", true)

	sResp, sRaw, _ := env.exitStart(t, exitQR, newUUIDv4(t))
	assertExitError(t, sResp, sRaw, http.StatusConflict, "EXIT_ALREADY_CONFIRMED", true)
}

func TestW8_02_Phase1TablesUnchangedAcrossMismatchAndMatch(t *testing.T) {
	env := newLiveEnv(t)
	orderID, exitQR := env.createPaidOrderForExit(t, configuredStoreID(), map[string]int{
		"89345601": 2,
		"89345602": 1,
	})

	snap := snapshotPhase1State(t, env.DB, orderID, []string{"89345601", "89345602", "89345603"})

	pResp, pRaw, _ := env.exitPreview(t, exitQR)
	require.Equal(t, http.StatusOK, pResp.StatusCode, "preview body: %s", string(pRaw))
	assertPhase1StateUnchanged(t, env.DB, snap)

	// MISMATCH
	k1 := newUUIDv4(t)
	_, _, s1 := env.exitStart(t, exitQR, k1)
	r1, b1, out1 := env.exitFinish(t, s1.ScanToken, []string{"89345601", "89345602", "89345603"}, k1)
	require.Equal(t, http.StatusCreated, r1.StatusCode, "mismatch body: %s", string(b1))
	require.Equal(t, "MISMATCH", out1.Result)
	assertPhase1StateUnchanged(t, env.DB, snap)

	// MATCH
	k2 := newUUIDv4(t)
	_, _, s2 := env.exitStart(t, exitQR, k2)
	r2, b2, out2 := env.exitFinish(t, s2.ScanToken, []string{"89345602", "89345601", "89345601"}, k2)
	require.Equal(t, http.StatusCreated, r2.StatusCode, "match body: %s", string(b2))
	require.Equal(t, "MATCH", out2.Result)
	assertPhase1StateUnchanged(t, env.DB, snap)

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	var totalRows, matchRows int
	require.NoError(t, env.DB.QueryRow(ctx, `SELECT COUNT(*) FROM exit_scan_attempts WHERE order_id = $1`, orderID).Scan(&totalRows))
	require.NoError(t, env.DB.QueryRow(ctx, `SELECT COUNT(*) FROM exit_scan_attempts WHERE order_id = $1 AND result = 'MATCH'`, orderID).Scan(&matchRows))
	assert.Equal(t, 2, totalRows)
	assert.Equal(t, 1, matchRows)
}
