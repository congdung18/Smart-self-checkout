package postgres_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"smart-self-checkout/internal/domain"
	"smart-self-checkout/internal/repository/postgres"
	"smart-self-checkout/internal/service"
)

func (f *exitFixture) assertAttempts(t *testing.T, total, matches int) {
	t.Helper()
	var n, m int
	err := f.pool.QueryRow(context.Background(), "SELECT count(*), count(*) FILTER (WHERE result='MATCH') FROM exit_scan_attempts WHERE order_id=$1", f.id).Scan(&n, &m)
	if err != nil || n != total || m != matches {
		t.Fatalf("attempts=%d matches=%d, want %d/%d: %v", n, m, total, matches, err)
	}
}

// A×2 + B×1. Try every non-empty batch within the bounds, saving the only MATCH for last.
func TestPostgres_ExitBasketMatrix(t *testing.T) {
	e := newTestEnv(t, openTestPool(t))
	a, b, c := e.insertProduct(100, 10, true), e.insertProduct(100, 10, true), e.insertProduct(100, 10, true)
	cart := e.createCartWithItem(a, 2)
	if _, err := e.cartSvc.AddItem(context.Background(), cart, b, 1); err != nil {
		t.Fatal(err)
	}
	f := paidExitFixture(t, e, cart, a, 500, 3*time.Second)
	checkExit(t, f.preview(f.qr), 200, "")
	paid := map[string]int{a: 2, b: 1}
	attempts := 0
	for na := 0; na <= 3; na++ {
		for nb := 0; nb <= 2; nb++ {
			for nc := 0; nc <= 2; nc++ {
				if na+nb+nc == 0 || (na == 2 && nb == 1 && nc == 0) {
					continue
				}
				attempts++
				t.Run(fmt.Sprintf("A%d_B%d_C%d", na, nb, nc), func(t *testing.T) {
					counts := map[string]int{a: na, b: nb}
					if nc > 0 {
						counts[c] = nc
					}
					var codes []string
					for _, code := range []string{c, b, a} {
						for range counts[code] {
							codes = append(codes, code)
						}
					}
					f.checkMismatch(t, paid, counts, codes)
				})
			}
		}
	}
	f.assertAttempts(t, attempts, 0)
	key := f.key()
	token := f.start(key)
	rec := f.finish(key, token, b, a, a)
	checkExit(t, rec, 201, "")
	f.assertAttempts(t, attempts+1, 1)
	checkExit(t, f.finish(key, token, a, a, b), 409, "IDEMPOTENCY_CONFLICT")
	checkExit(t, f.finish(key, token, b, a, a), 200, "")
	checkExit(t, f.preview(f.qr), 409, "EXIT_ALREADY_CONFIRMED")
	f.assertAttempts(t, attempts+1, 1)
}

func (f *exitFixture) checkMismatch(t *testing.T, paid, counts map[string]int, codes []string) {
	t.Helper()
	key := f.key()
	rec := f.finish(key, f.start(key), codes...)
	checkExit(t, rec, 201, "")
	var result domain.ExitAttempt
	if err := json.Unmarshal(rec.Body.Bytes(), &result); err != nil || result.Result != "MISMATCH" {
		t.Fatalf("unexpected result %s", rec.Body)
	}

	for _, row := range result.Comparison {
		scanned, ok := counts[row.Barcode]
		expected := paid[row.Barcode]
		status := "MATCH"
		switch {
		case expected == 0:
			status = "UNEXPECTED"
		case scanned < expected:
			status = "MISSING"
		case scanned > expected:
			status = "EXCESS"
		}
		if !ok || row.Scanned != scanned || row.Expected != expected || row.Delta != scanned-expected || row.Status != status {
			t.Fatalf("incorrect comparison %+v, want %d/%d %s", row, scanned, expected, status)
		}
		delete(counts, row.Barcode)
	}
	if len(counts) != 0 {
		t.Fatalf("missing rows: %v", counts)
	}
}

func TestPostgres_ExitKeyCollision(t *testing.T) {
	for _, differentOrders := range []bool{false, true} {
		t.Run(fmt.Sprintf("different_orders_%t", differentOrders), func(t *testing.T) {
			first := setupExit(t)
			second := first
			key := first.key()
			token := first.start(key)
			otherToken := token
			otherCodes := []string{first.barcode}
			if differentOrders {
				cart := first.createCartWithItem(first.barcode, 2)
				second = paidExitFixture(t, first.testEnv, cart, first.barcode, 500, 3*time.Second)
				otherToken = second.start(key)
				otherCodes = append(otherCodes, first.barcode)
			}
			start := make(chan struct{})
			done := make(chan *httptest.ResponseRecorder, 1)
			go func() { <-start; done <- first.finish(key, token, first.barcode, first.barcode) }()
			close(start)
			right := second.finish(key, otherToken, otherCodes...)
			left := <-done
			winner, loser := first, second
			secondWon := right.Code == 201
			if secondWon {
				left, right = right, left
				winner, loser = loser, winner
			}
			checkExit(t, left, 201, "")
			checkExit(t, right, 409, "IDEMPOTENCY_CONFLICT")
			if differentOrders {
				winner.assertAttempts(t, 1, 1)
				loser.assertAttempts(t, 0, 0)
				fresh := loser.key()
				checkExit(t, loser.finish(fresh, loser.start(fresh), loser.barcode, loser.barcode), 201, "")
				loser.assertAttempts(t, 1, 1)
			} else {
				var attempt domain.ExitAttempt
				if err := json.Unmarshal(left.Body.Bytes(), &attempt); err != nil {
					t.Fatal(err)
				}
				checkExit(t, first.finish(key, token, first.barcode, first.barcode, first.barcode), 409, "IDEMPOTENCY_CONFLICT")
				if secondWon {
					if attempt.Result != "MISMATCH" {
						t.Fatal("accepted missing unit")
					}
					first.assertAttempts(t, 1, 0)
				} else {
					if attempt.Result != "MATCH" {
						t.Fatal("rejected exact batch")
					}
					first.assertAttempts(t, 1, 1)
				}
			}
		})
	}
}

func TestPostgres_ExitCancelRestartAndLostResponse(t *testing.T) {
	f := setupExit(t)
	checkExit(t, f.preview(f.qr), 200, "")
	f.start(f.key()) // Customer cancels before finish.
	checkExit(t, f.preview(f.qr), 200, "")
	f.assertAttempts(t, 0, 0)
	key := f.key()
	token := f.start(strings.ToUpper(key))
	unknown := strings.Repeat("đ", 64)
	other := f.insertProduct(50, 2, true)
	codes := []string{other, " 001", "1", "001", "\t" + unknown + "\n"}
	rec := f.finish(key, token, codes...)
	checkExit(t, rec, 201, "")
	var saved domain.ExitAttempt
	if err := json.Unmarshal(rec.Body.Bytes(), &saved); err != nil || saved.Result != "MISMATCH" {
		t.Fatal("expected mismatch")
	}
	want := map[string]int{other: 1, "001": 2, "1": 1, unknown: 1, f.barcode: 0}
	for _, row := range saved.Comparison {
		n, ok := want[row.Barcode]
		if !ok || n != row.Scanned {
			t.Fatalf("lost barcode identity: %+v", row)
		}
		delete(want, row.Barcode)
	}
	if len(want) != 0 {
		t.Fatalf("missing barcodes %v", want)
	}
	// A lost response may be retried after the catalog changes.
	ctx := context.Background()
	if _, err := f.pool.Exec(ctx, "UPDATE products SET name='changed' WHERE barcode=$1", other); err != nil {
		t.Fatal(err)
	}
	retry := f.finish(strings.ToUpper(key), token, codes...)
	checkExit(t, retry, 200, "")
	if retry.Body.String() != rec.Body.String() {
		t.Fatal("retry recomputed the saved comparison")
	}
	f.assertAttempts(t, 1, 0)
}

// Only the clock is controlled. Use real transactions, locks and saved attempts.
type exitClock struct {
	domain.ExitRepository
	now time.Time
}

func (r *exitClock) ExitState(ctx context.Context, id string) (time.Time, *time.Time, error) {
	_, confirmed, err := r.ExitRepository.ExitState(ctx, id)
	return r.now, confirmed, err
}

func TestPostgres_ExitExactBoundaries(t *testing.T) {
	f := setupExit(t)
	ctx := context.Background()
	repo := &exitClock{ExitRepository: postgres.NewExitRepository(f.pool)}
	order, err := repo.ExitOrder(ctx, f.id, false)
	if err != nil {
		t.Fatal(err)
	}
	cfg := service.ExitServiceConfig{StoreID: order.StoreID, SigningSecret: f.exitSecret, QRTTL: 30 * time.Minute, ScanMaxDuration: 2 * time.Minute, MaxScanItems: 500, TxTimeout: 3 * time.Second}
	svc := service.NewExitService(repo, f.txManager, cfg)
	expiry := order.PaidAt.Add(cfg.QRTTL)
	repo.now = expiry.Add(-time.Microsecond)
	key, lateKey, matchKey := f.key(), f.key(), f.key()
	start := func(k string) string {
		scan, err := svc.Start(ctx, k, f.qr)
		if err != nil || !scan.FinishBy.Equal(repo.now.Add(cfg.ScanMaxDuration)) {
			t.Fatalf("unexpected scan deadline: %v", err)
		}
		return scan.Token
	}
	token, lateToken, matchToken := start(key), start(lateKey), start(matchKey)
	deadline := repo.now.Add(cfg.ScanMaxDuration)
	repo.now = expiry
	if _, err := svc.Preview(ctx, f.qr); err != domain.ErrExitExpired {
		t.Fatalf("preview at expiry: %v", err)
	}
	missing := []string{f.barcode}
	full := []string{f.barcode, f.barcode}
	mismatch, replay, err := svc.Finish(ctx, key, token, missing)
	if err != nil || replay || mismatch.Result != "MISMATCH" {
		t.Fatalf("in-flight mismatch: %v", err)
	}
	if _, err := svc.Start(ctx, f.key(), f.qr); err != domain.ErrExitExpired {
		t.Fatalf("mismatch extended QR validity: %v", err)
	}
	repo.now = deadline
	if _, _, err := svc.Finish(ctx, lateKey, lateToken, full); err != domain.ErrScanDeadline {
		t.Fatalf("finish at deadline: %v", err)
	}
	f.assertAttempts(t, 1, 0)
	// Independent request at the last valid microsecond.
	repo.now = deadline.Add(-time.Microsecond)
	match, replay, err := svc.Finish(ctx, matchKey, matchToken, full)
	if err != nil || replay || match.Result != "MATCH" {
		t.Fatalf("last valid finish: %v", err)
	}
	repo.now = deadline.Add(time.Hour)
	for _, tc := range []struct {
		k, token string
		codes    []string
		saved    *domain.ExitAttempt
	}{
		{key, token, missing, mismatch}, {matchKey, matchToken, full, match},
	} {
		got, replay, err := svc.Finish(ctx, tc.k, tc.token, tc.codes)
		if err != nil || !replay || got.ID != tc.saved.ID || got.Result != tc.saved.Result || !got.CheckedAt.Equal(tc.saved.CheckedAt) {
			t.Fatalf("lost replay after both deadlines: %v", err)
		}
	}
	if _, _, err := svc.Finish(ctx, key, token, full); err != domain.ErrExitConflict {
		t.Fatalf("changed replay after expiry: %v", err)
	}
	f.assertAttempts(t, 2, 1)
}

func TestPostgres_ExitInvalidFinishDoesNotConsumeKey(t *testing.T) {
	f := setupExit(t)
	key := f.key()
	token := f.start(key)
	body := func(scans any) map[string]any {
		return map[string]any{"action": "finish", "scan_token": token, "scanned_barcodes": scans}
	}
	for _, tc := range []struct {
		name  string
		scans any
	}{
		{"empty", []string{}}, {"null", nil}, {"nullElement", []any{f.barcode, nil}},
		{"wrongType", []any{f.barcode, 123}}, {"scalar", f.barcode},
		{"whitespace", []string{f.barcode, "\u00a0\t"}},
		{"tooLong", []string{strings.Repeat("đ", 65)}}, {"nul", []string{"ab\x00cd"}},
		{"overLimit", slices.Repeat([]string{f.barcode}, 501)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			checkExit(t, requestExit(f.api, exitPath+"verify", key, body(tc.scans)), 400, "INVALID_REQUEST")
		})
	}
	full := []string{f.barcode, f.barcode}
	valid := body(full)
	raw, err := json.Marshal(valid)
	if err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodPost, exitPath+"verify", strings.NewReader(string(raw)))
	req.Header.Add("Idempotency-Key", key)
	req.Header.Add("Idempotency-Key", key)
	rec := httptest.NewRecorder()
	f.api.ServeHTTP(rec, req)
	checkExit(t, rec, 400, "INVALID_REQUEST")
	valid["exit_qr_payload"] = f.qr
	checkExit(t, requestExit(f.api, exitPath+"verify", key, valid), 400, "INVALID_REQUEST")
	checkExit(t, f.finish(key, f.qr, full...), 400, "INVALID_REQUEST")
	checkExit(t, f.preview(token), 422, "INVALID_EXIT_QR")
	f.assertAttempts(t, 0, 0)
	checkExit(t, f.finish(key, token, full...), 201, "")
	checkExit(t, f.finish(key, token+"x", full...), 400, "INVALID_REQUEST")
	f.assertAttempts(t, 1, 1)
}

// Simulate a timeout either side of COMMIT without changing the production DB adapter.
type interruptedTx struct {
	domain.TxManager
	afterCommit bool
}

func (tx interruptedTx) ExecTx(ctx context.Context, fn func(context.Context) error) error {
	err := tx.TxManager.ExecTx(ctx, func(ctx context.Context) error {
		if err := fn(ctx); err != nil {
			return err
		}
		if !tx.afterCommit {
			return context.DeadlineExceeded
		}
		return nil
	})
	if err != nil {
		return err
	}
	return context.DeadlineExceeded
}

func TestPostgres_ExitUncertainCommit(t *testing.T) {
	for _, committed := range []bool{false, true} {
		t.Run(fmt.Sprintf("committed_%t", committed), func(t *testing.T) {
			f := setupExit(t)
			key := f.key()
			token := f.start(key)
			tx := interruptedTx{TxManager: f.txManager, afterCommit: committed}
			svc := service.NewExitService(postgres.NewExitRepository(f.pool), tx, service.ExitServiceConfig{
				StoreID: "STORE-INT", SigningSecret: f.exitSecret, QRTTL: 30 * time.Minute, ScanMaxDuration: 2 * time.Minute, MaxScanItems: 500, TxTimeout: 3 * time.Second,
			})
			codes := []string{f.barcode, f.barcode}
			got, replay, err := svc.Finish(context.Background(), key, token, codes)
			if err != context.DeadlineExceeded || got != nil || replay {
				t.Fatalf("unexpected timeout result: %v, replay=%t", err, replay)
			}
			status := http.StatusCreated
			if committed {
				f.assertAttempts(t, 1, 1)
				status = http.StatusOK
			} else {
				f.assertAttempts(t, 0, 0)
			}
			retry := f.finish(key, token, codes...)
			checkExit(t, retry, status, "")
			again := f.finish(key, token, codes...)
			checkExit(t, again, 200, "")
			if retry.Body.String() != again.Body.String() {
				t.Fatal("retry changed attempt")
			}
			f.assertAttempts(t, 1, 1)
		})
	}
}
