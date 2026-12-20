package postgres_test

import (
	"bytes"
	"context"
	"encoding/json"
	"log"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"smart-self-checkout/internal/domain"
)

// A receipt can change between start and finish. Recheck it even on a saved retry.
func TestPostgres_ExitRevalidatePayment(t *testing.T) {
	f := setupExit(t)
	ctx := context.Background()
	key, fresh := f.key(), f.key()
	token, freshToken := f.start(key), f.start(fresh)
	saved := f.finish(key, token, f.barcode)
	checkExit(t, saved, 201, "")
	var paidAt time.Time
	if err := f.pool.QueryRow(ctx, "SELECT paid_at FROM orders WHERE id=$1", f.id).Scan(&paidAt); err != nil {
		t.Fatal(err)
	}
	setState := func(status string, paid *time.Time) {
		t.Helper()
		if _, err := f.pool.Exec(ctx, "UPDATE orders SET status=$2, paid_at=$3 WHERE id=$1", f.id, status, paid); err != nil {
			t.Fatal(err)
		}
	}
	for _, tc := range []struct {
		status string
		paid   *time.Time
	}{
		{"CANCELLED", &paidAt}, {"EXPIRED", &paidAt}, {"PENDING", &paidAt}, {"PAID", nil},
	} {
		t.Run(tc.status, func(t *testing.T) {
			setState(tc.status, tc.paid)
			checkExit(t, f.preview(f.qr), 422, "ORDER_NOT_PAID")
			checkExit(t, f.finish(key, token, f.barcode), 422, "ORDER_NOT_PAID")
			checkExit(t, f.finish(fresh, freshToken, f.barcode, f.barcode), 422, "ORDER_NOT_PAID")
			f.assertAttempts(t, 1, 0)
		})
	}
	setState("PAID", &paidAt)
	replay := f.finish(key, token, f.barcode)
	checkExit(t, replay, 200, "")
	if !bytes.Equal(replay.Body.Bytes(), saved.Body.Bytes()) {
		t.Fatal("saved mismatch changed")
	}
	checkExit(t, f.finish(fresh, freshToken, f.barcode, f.barcode), 201, "")
	f.assertAttempts(t, 2, 1)
}

// Simulate two tabs. A late mismatch must never overwrite the winning confirmation.
func TestPostgres_ExitMixedConcurrentBatches(t *testing.T) {
	f := setupExit(t)
	correct, short := f.key(), f.key()
	correctToken, shortToken := f.start(correct), f.start(short)
	done := make(chan *httptest.ResponseRecorder, 1)
	go func() { done <- f.finish(short, shortToken, f.barcode) }()
	match := f.finish(correct, correctToken, f.barcode, f.barcode)
	mismatch := <-done
	checkExit(t, match, 201, "")
	var attempt domain.ExitAttempt
	if err := json.Unmarshal(match.Body.Bytes(), &attempt); err != nil || attempt.Result != "MATCH" || attempt.CheckedAt.IsZero() {
		t.Fatal("missing confirmation")
	}
	checkConfirmed := func(rec *httptest.ResponseRecorder) {
		t.Helper()
		checkExit(t, rec, 409, "EXIT_ALREADY_CONFIRMED")
		var response struct {
			At time.Time `json:"confirmed_at"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &response); err != nil || !response.At.Equal(attempt.CheckedAt) {
			t.Fatal("confirmation timestamp changed")
		}
	}
	retry := f.finish(short, shortToken, f.barcode)
	if mismatch.Code == 201 {
		checkExit(t, retry, 200, "")
		if !bytes.Equal(mismatch.Body.Bytes(), retry.Body.Bytes()) {
			t.Fatal("lost earlier mismatch")
		}
		f.assertAttempts(t, 2, 1)
	} else {
		checkConfirmed(mismatch)
		checkConfirmed(retry)
		f.assertAttempts(t, 1, 1)
	}
	checkConfirmed(f.preview(f.qr))
	checkConfirmed(requestExit(f.api, exitPath+"verify", f.key(), map[string]string{"action": "start", "exit_qr_payload": f.qr}))
}

func TestPostgres_ExitRejectReceiptAsBarcode(t *testing.T) {
	f := setupExit(t)
	other := setupExit(t)
	key := f.key()
	token := f.start(key)
	for _, qr := range []string{f.qr, " \t" + other.qr + "\n"} {
		rec := f.finish(key, token, f.barcode, qr)
		if strings.Contains(rec.Body.String(), strings.TrimSpace(qr)) {
			t.Error("receipt echoed in response")
		}
		f.assertAttempts(t, 0, 0)
		checkExit(t, rec, 400, "INVALID_REQUEST")
	}
	checkExit(t, f.finish(key, token, f.barcode, f.barcode), 201, "")
	f.assertAttempts(t, 1, 1)
}

func TestPostgres_ExitSessionPrivacy(t *testing.T) {
	f := setupExit(t)
	var logs bytes.Buffer
	out := log.Writer()
	log.SetOutput(&logs)
	defer log.SetOutput(out)
	preview := f.preview(f.qr)
	checkExit(t, preview, 200, "")
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(preview.Body.Bytes(), &fields); err != nil || len(fields) != 2 || fields["order_id"] == nil || fields["exit_expires_at"] == nil {
		t.Fatal("unexpected preview fields")
	}
	key := f.key()
	token := f.start(key)
	failed := f.finish(key, token+"x", f.barcode)
	checkExit(t, failed, 400, "INVALID_REQUEST")
	success := f.finish(key, token, f.barcode, f.barcode)
	checkExit(t, success, 201, "")
	var stored string
	if err := f.pool.QueryRow(context.Background(), "SELECT to_jsonb(a)::text FROM exit_scan_attempts a WHERE order_id=$1", f.id).Scan(&stored); err != nil {
		t.Fatal(err)
	}
	for name, data := range map[string]string{"log": logs.String(), "attempt": stored, "preview": preview.Body.String(), "error": failed.Body.String(), "success": success.Body.String()} {
		if strings.Contains(data, f.qr) || strings.Contains(data, token) || strings.Contains(data, f.exitSecret) {
			t.Errorf("sensitive data in %s", name)
		}
	}
}

func TestPostgres_ExitFullBatchAtConfiguredLimit(t *testing.T) {
	const units = 501
	e := newTestEnv(t, openTestPool(t))
	code := e.insertProduct(10, units, true)
	cart := e.createCartWithItem(code, units)
	f := paidExitFixture(t, e, cart, code, units, 3*time.Second)
	key := f.key()
	token := f.start(key)
	codes := slices.Repeat([]string{code}, units)
	checkExit(t, f.finish(key, token, append(codes, code)...), 400, "INVALID_REQUEST")
	f.assertAttempts(t, 0, 0)
	rec := f.finish(key, token, codes...)
	checkExit(t, rec, 201, "")
	var result domain.ExitAttempt
	if err := json.Unmarshal(rec.Body.Bytes(), &result); err != nil || result.Result != "MATCH" || len(result.Comparison) != 1 || result.Comparison[0].Expected != units || result.Comparison[0].Scanned != units {
		t.Fatal("incorrect full batch aggregation")
	}
	checkExit(t, f.finish(key, token, codes...), 200, "")
	f.assertAttempts(t, 1, 1)
}
