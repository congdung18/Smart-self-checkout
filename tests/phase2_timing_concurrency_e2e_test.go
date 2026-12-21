package tests_test

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestP2_E2E_GoldenConveyorJourneyW5ToW8(t *testing.T) {
	env := newContractEnv(t)

	// Paid A x2, B x1
	const itemA = "89345601"
	const itemB = "89345602"
	const itemC = "89345603"
	orderID, exitQR := env.createPaidOrderForExit(t, configuredStoreID(), map[string]int{
		itemA: 2,
		itemB: 1,
	})

	var snap phase1OrderSnapshot
	if env.DB != nil {
		snap = snapshotPhase1State(t, env.DB, orderID, []string{itemA, itemB, itemC})
	}

	// W5: Preview once
	pResp, pRaw, pOut := env.exitPreview(t, exitQR)
	require.Equal(t, http.StatusOK, pResp.StatusCode, "preview body: %s", string(pRaw))
	require.Equal(t, orderID, pOut.OrderID)

	// W6–W7 (Attempt 1): Start & finish [A, B, C] -> 201 MISMATCH (C=UNEXPECTED, A=MISSING, B=MATCH)
	k1 := newUUIDv4(t)
	sResp1, sRaw1, sOut1 := env.exitStart(t, exitQR, k1)
	require.Equal(t, http.StatusOK, sResp1.StatusCode, "start 1 body: %s", string(sRaw1))

	fResp1, fRaw1, fOut1 := env.exitFinish(t, sOut1.ScanToken, []string{itemA, itemB, itemC}, k1)
	require.Equal(t, http.StatusCreated, fResp1.StatusCode, "finish 1 body: %s", string(fRaw1))
	require.Equal(t, "MISMATCH", fOut1.Result)

	rows1 := make(map[string]ExitComparisonRow, len(fOut1.Comparison))
	for _, r := range fOut1.Comparison {
		rows1[r.Barcode] = r
	}
	assert.Equal(t, "MISSING", rows1[itemA].Status)
	assert.Equal(t, -1, rows1[itemA].Delta)
	assert.Equal(t, "MATCH", rows1[itemB].Status)
	assert.Equal(t, 0, rows1[itemB].Delta)
	assert.Equal(t, "UNEXPECTED", rows1[itemC].Status)
	assert.Equal(t, 1, rows1[itemC].Delta)

	// W8 (Attempt 2): Rescan with same QR and a fresh UUID v4 key (no new preview) -> [B, A, A] -> 201 MATCH
	k2 := newUUIDv4(t)
	sResp2, sRaw2, sOut2 := env.exitStart(t, exitQR, k2)
	require.Equal(t, http.StatusOK, sResp2.StatusCode, "start 2 body: %s", string(sRaw2))

	fResp2, fRaw2, fOut2 := env.exitFinish(t, sOut2.ScanToken, []string{itemB, itemA, itemA}, k2)
	require.Equal(t, http.StatusCreated, fResp2.StatusCode, "finish 2 body: %s", string(fRaw2))
	require.Equal(t, "MATCH", fOut2.Result)

	// Reuse QR -> 409 EXIT_ALREADY_CONFIRMED with confirmed_at
	pReuse, pReuseRaw, _ := env.exitPreview(t, exitQR)
	assertExitError(t, pReuse, pReuseRaw, http.StatusConflict, "EXIT_ALREADY_CONFIRMED", true)

	sReuse, sReuseRaw, _ := env.exitStart(t, exitQR, newUUIDv4(t))
	assertExitError(t, sReuse, sReuseRaw, http.StatusConflict, "EXIT_ALREADY_CONFIRMED", true)

	if env.DB != nil {
		assertPhase1StateUnchanged(t, env.DB, snap)
	}
}

func TestP2_Timing_01_FinishAfterQRExpiryBeforeDeadlineSucceeds(t *testing.T) {
	env := newLiveEnv(t)
	orderID, exitQR := env.createPaidOrderForExit(t, configuredStoreID(), map[string]int{
		"89345601": 1,
	})

	key := newUUIDv4(t)
	sResp, sRaw, sOut := env.exitStart(t, exitQR, key)
	require.Equal(t, http.StatusOK, sResp.StatusCode, "start body: %s", string(sRaw))

	// Expire the Exit QR after scan start while finish_by is still in the future.
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_, err := env.DB.Exec(ctx, `UPDATE orders SET paid_at = NOW() - INTERVAL '24 hours' WHERE id = $1`, orderID)
	require.NoError(t, err)

	fResp, fRaw, fOut := env.exitFinish(t, sOut.ScanToken, []string{"89345601"}, key)
	require.Equal(t, http.StatusCreated, fResp.StatusCode, "finish after QR expiry before finish_by must succeed; body: %s", string(fRaw))
	require.Equal(t, "MATCH", fOut.Result)
}

func TestP2_Timing_02_FinishAtOrAfterDeadlineReturns410(t *testing.T) {
	if os.Getenv("TEST_API_URL") == "" {
		t.Setenv("EXIT_SCAN_MAX_SECONDS", "1")
	}
	env := newContractEnv(t)
	orderID, exitQR := env.createPaidOrderForExit(t, configuredStoreID(), map[string]int{
		"89345601": 1,
	})

	key := newUUIDv4(t)
	sResp, sRaw, sOut := env.exitStart(t, exitQR, key)
	require.Equal(t, http.StatusOK, sResp.StatusCode, "start body: %s", string(sRaw))

	remaining := time.Until(sOut.FinishBy)
	if remaining > 5*time.Second {
		if os.Getenv("QA_REQUIRE_LIVE") == "1" {
			t.Fatalf("QA_REQUIRE_LIVE=1 requires EXIT_SCAN_MAX_SECONDS<=5 (got finish_by %v away)", remaining)
		}
		t.Skipf("live server finish_by is %v away (set EXIT_SCAN_MAX_SECONDS<=5 to test live deadline expiry)", remaining)
	}

	if env.DB != nil {
		// Sleep until ~500ms before finish_by so the FOR UPDATE lock hold stays well under EXIT_TX_TIMEOUT_SECONDS
		// while giving enough margin to prove finish blocks on the lock before finish_by.
		if remaining > 600*time.Millisecond {
			time.Sleep(remaining - 500*time.Millisecond)
			remaining = time.Until(sOut.FinishBy)
		}
		require.Greater(t, remaining, 50*time.Millisecond, "must acquire FOR UPDATE lock before finish_by")

		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		tx, err := env.DB.Begin(ctx)
		require.NoError(t, err)
		defer func() {
			_ = tx.Rollback(context.Background())
		}()

		var lockedID string
		var holderPID int32
		require.NoError(t, tx.QueryRow(ctx, `SELECT id, pg_backend_pid() FROM orders WHERE id = $1 FOR UPDATE`, orderID).Scan(&lockedID, &holderPID))

		finishBody, err := json.Marshal(ExitVerifyFinishRequest{
			Action:          "finish",
			ScanToken:       sOut.ScanToken,
			ScannedBarcodes: []string{"89345601"},
		})
		require.NoError(t, err)

		type finishOutcome struct {
			resp *http.Response
			raw  []byte
			err  error
		}
		doneCh := make(chan finishOutcome, 1)
		go func() {
			req, reqErr := http.NewRequest(http.MethodPost, env.BaseURL+"/exit-simulator/verify", bytes.NewReader(finishBody))
			if reqErr != nil {
				doneCh <- finishOutcome{err: reqErr}
				return
			}
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("Idempotency-Key", key)
			resp, doErr := env.Client.Do(req)
			if doErr != nil {
				doneCh <- finishOutcome{err: doErr}
				return
			}
			raw, readErr := io.ReadAll(resp.Body)
			_ = resp.Body.Close()
			doneCh <- finishOutcome{resp: resp, raw: raw, err: readErr}
		}()

		blockedBeforeDeadline := false
		for time.Now().Before(sOut.FinishBy) {
			select {
			case early := <-doneCh:
				status := 0
				if early.resp != nil {
					status = early.resp.StatusCode
				}
				t.Fatalf("finish returned before lock was released: err=%v status=%d body=%s", early.err, status, string(early.raw))
			default:
			}
			var blocked, beforeDeadline bool
			err := env.DB.QueryRow(ctx, `
				SELECT EXISTS (
					SELECT 1 FROM pg_stat_activity WHERE $1 = ANY(pg_blocking_pids(pid))
				), clock_timestamp() < $2
			`, holderPID, sOut.FinishBy).Scan(&blocked, &beforeDeadline)
			require.NoError(t, err)
			if blocked && beforeDeadline {
				blockedBeforeDeadline = true
				break
			}
			time.Sleep(10 * time.Millisecond)
		}
		require.True(t, blockedBeforeDeadline, "finish must block on FOR UPDATE lock before finish_by")

		if wait := time.Until(sOut.FinishBy.Add(150 * time.Millisecond)); wait > 0 {
			time.Sleep(wait)
		}
		require.NoError(t, tx.Rollback(ctx))

		outcome := <-doneCh
		require.NoError(t, outcome.err)
		require.False(t, time.Now().Before(sOut.FinishBy), "finish must wait on FOR UPDATE lock past finish_by")
		assertExitError(t, outcome.resp, outcome.raw, http.StatusGone, "SCAN_DEADLINE_EXCEEDED", false)

		var attempts int
		require.NoError(t, env.DB.QueryRow(ctx, `SELECT COUNT(*) FROM exit_scan_attempts WHERE order_id = $1`, orderID).Scan(&attempts))
		require.Equal(t, 0, attempts, "410 SCAN_DEADLINE_EXCEEDED must write 0 rows to exit_scan_attempts")
		return
	}

	if remaining >= 0 {
		time.Sleep(remaining + 50*time.Millisecond)
	}
	fResp, fRaw, _ := env.exitFinish(t, sOut.ScanToken, []string{"89345601"}, key)
	assertExitError(t, fResp, fRaw, http.StatusGone, "SCAN_DEADLINE_EXCEEDED", false)
}

func TestP2_Idempotency_01_SameKeyAndOrderedBarcodesReplays200EvenAfterMatchAndExpiry(t *testing.T) {
	env := newContractEnv(t)
	orderID, exitQR := env.createPaidOrderForExit(t, configuredStoreID(), map[string]int{
		"89345601": 1,
		"89345602": 1,
	})

	key := newUUIDv4(t)
	sResp, sRaw, sOut := env.exitStart(t, exitQR, key)
	require.Equal(t, http.StatusOK, sResp.StatusCode, "start body: %s", string(sRaw))

	barcodes := []string{"89345602", "89345601"}
	r1, b1, out1 := env.exitFinish(t, sOut.ScanToken, barcodes, key)
	require.Equal(t, http.StatusCreated, r1.StatusCode, "first finish body: %s", string(b1))
	require.Equal(t, "MATCH", out1.Result)

	// Immediate retry after MATCH returns 200 with identical attempt_id.
	r2, b2, out2 := env.exitFinish(t, sOut.ScanToken, barcodes, key)
	require.Equal(t, http.StatusOK, r2.StatusCode, "replayed finish body: %s", string(b2))
	require.Equal(t, out1.AttemptID, out2.AttemptID)
	require.Equal(t, out1.Result, out2.Result)

	if env.DB != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_, err := env.DB.Exec(ctx, `UPDATE orders SET paid_at = NOW() - INTERVAL '24 hours' WHERE id = $1`, orderID)
		require.NoError(t, err)

		r3, b3, out3 := env.exitFinish(t, sOut.ScanToken, barcodes, key)
		require.Equal(t, http.StatusOK, r3.StatusCode, "replayed finish after QR expiry body: %s", string(b3))
		require.Equal(t, out1.AttemptID, out3.AttemptID)
	}
}

func TestP2_Idempotency_02_SameKeyAlteredBarcodesOrOrderReturns409(t *testing.T) {
	env := newContractEnv(t)
	_, exitQR := env.createPaidOrderForExit(t, configuredStoreID(), map[string]int{
		"89345601": 1,
		"89345602": 1,
	})

	key := newUUIDv4(t)
	sResp, sRaw, sOut := env.exitStart(t, exitQR, key)
	require.Equal(t, http.StatusOK, sResp.StatusCode, "start body: %s", string(sRaw))

	r1, b1, _ := env.exitFinish(t, sOut.ScanToken, []string{"89345601", "89345602"}, key)
	require.Equal(t, http.StatusCreated, r1.StatusCode, "first finish body: %s", string(b1))

	// Altered barcode list
	r2, b2, _ := env.exitFinish(t, sOut.ScanToken, []string{"89345601", "89345602", "89345603"}, key)
	assertExitError(t, r2, b2, http.StatusConflict, "IDEMPOTENCY_CONFLICT", false)

	// Same multiset but different order
	r3, b3, _ := env.exitFinish(t, sOut.ScanToken, []string{"89345602", "89345601"}, key)
	assertExitError(t, r3, b3, http.StatusConflict, "IDEMPOTENCY_CONFLICT", false)
}

func TestP2_Concurrency_01_DistinctKeysFinishRaceYieldsSingleMatch(t *testing.T) {
	env := newContractEnv(t)
	orderID, exitQR := env.createPaidOrderForExit(t, configuredStoreID(), map[string]int{
		"89345601": 2,
	})

	const workers = 5
	keys := make([]string, workers)
	tokens := make([]string, workers)
	for i := 0; i < workers; i++ {
		keys[i] = newUUIDv4(t)
		sResp, sRaw, sOut := env.exitStart(t, exitQR, keys[i])
		require.Equal(t, http.StatusOK, sResp.StatusCode, "start %d body: %s", i, string(sRaw))
		tokens[i] = sOut.ScanToken
	}

	var wg sync.WaitGroup
	codes := make([]int, workers)
	bodies := make([][]byte, workers)
	errs := make([]error, workers)
	start := make(chan struct{})

	wg.Add(workers)
	for i := 0; i < workers; i++ {
		i := i
		rawReq, err := json.Marshal(ExitVerifyFinishRequest{
			Action:          "finish",
			ScanToken:       tokens[i],
			ScannedBarcodes: []string{"89345601", "89345601"},
		})
		require.NoError(t, err)

		go func() {
			defer wg.Done()
			<-start
			code, b, reqErr := env.doRaw(http.MethodPost, "/exit-simulator/verify", rawReq, map[string]string{
				"Idempotency-Key": keys[i],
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
	for i := 0; i < workers; i++ {
		require.NoError(t, errs[i])
		switch codes[i] {
		case http.StatusCreated:
			createdCount++
			var okResp ExitVerifyFinishResponse
			require.NoError(t, json.Unmarshal(bodies[i], &okResp))
			require.Equal(t, "MATCH", okResp.Result)
		case http.StatusConflict:
			conflictCount++
			var errResp ExitErrorResponse
			require.NoError(t, json.Unmarshal(bodies[i], &errResp))
			require.Equal(t, "EXIT_ALREADY_CONFIRMED", errResp.Error)
			require.NotNil(t, errResp.ConfirmedAt)
		default:
			t.Fatalf("unexpected status %d body=%s", codes[i], string(bodies[i]))
		}
	}
	require.Equal(t, 1, createdCount, "exactly 1 concurrent finish may win 201 MATCH; got codes=%v", codes)
	require.Equal(t, workers-1, conflictCount)

	if env.DB != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		var matchCount int
		require.NoError(t, env.DB.QueryRow(ctx, `SELECT COUNT(*) FROM exit_scan_attempts WHERE order_id = $1 AND result = 'MATCH'`, orderID).Scan(&matchCount))
		require.Equal(t, 1, matchCount)
	}
}

func TestP2_Concurrency_02_SameKeyFinishRaceYieldsOne201And200Replays(t *testing.T) {
	env := newContractEnv(t)
	orderID, exitQR := env.createPaidOrderForExit(t, configuredStoreID(), map[string]int{
		"89345601": 2,
	})

	key := newUUIDv4(t)
	sResp, sRaw, sOut := env.exitStart(t, exitQR, key)
	require.Equal(t, http.StatusOK, sResp.StatusCode, "start body: %s", string(sRaw))

	rawReq, err := json.Marshal(ExitVerifyFinishRequest{
		Action:          "finish",
		ScanToken:       sOut.ScanToken,
		ScannedBarcodes: []string{"89345601", "89345601"},
	})
	require.NoError(t, err)

	const workers = 5
	var wg sync.WaitGroup
	codes := make([]int, workers)
	bodies := make([][]byte, workers)
	errs := make([]error, workers)
	start := make(chan struct{})

	wg.Add(workers)
	for i := 0; i < workers; i++ {
		i := i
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
	replayCount := 0
	var attemptID string
	for i := 0; i < workers; i++ {
		require.NoError(t, errs[i])
		require.Contains(t, []int{http.StatusCreated, http.StatusOK}, codes[i], "body=%s", string(bodies[i]))
		if codes[i] == http.StatusCreated {
			createdCount++
		} else {
			replayCount++
		}
		var out ExitVerifyFinishResponse
		require.NoError(t, json.Unmarshal(bodies[i], &out))
		require.Equal(t, "MATCH", out.Result)
		require.NotEmpty(t, out.AttemptID)
		if attemptID == "" {
			attemptID = out.AttemptID
		} else {
			require.Equal(t, attemptID, out.AttemptID)
		}
	}
	require.Equal(t, 1, createdCount, "exactly 1 call may return 201 Created; got codes=%v", codes)
	require.Equal(t, workers-1, replayCount)

	if env.DB != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		var cnt int
		require.NoError(t, env.DB.QueryRow(ctx, `SELECT COUNT(*) FROM exit_scan_attempts WHERE order_id = $1`, orderID).Scan(&cnt))
		require.Equal(t, 1, cnt)
	}
}
