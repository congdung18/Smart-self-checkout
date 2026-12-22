package service

import (
	"context"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"smart-self-checkout/internal/domain"
	"smart-self-checkout/pkg/exitqr"
)

var uuidV4 = regexp.MustCompile(`(?i)^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$`)

type ExitServiceConfig struct {
	StoreID         string
	SigningSecret   string
	QRTTL           time.Duration
	ScanMaxDuration time.Duration
	MaxScanItems    int
	TxTimeout       time.Duration
}

type ExitService struct {
	repo domain.ExitRepository
	tx   domain.TxManager
	cfg  ExitServiceConfig
}

func NewExitService(repo domain.ExitRepository, tx domain.TxManager, cfg ExitServiceConfig) *ExitService {
	return &ExitService{repo: repo, tx: tx, cfg: cfg}
}

func (s *ExitService) Products(ctx context.Context) ([]domain.ExitProduct, error) {
	items, err := s.repo.ActiveProducts(ctx)
	if err != nil {
		return nil, err
	}
	return slices.DeleteFunc(items, func(item domain.ExitProduct) bool {
		return exitqr.LooksLikeExitPayload(item.Barcode)
	}), nil
}

func (s *ExitService) paidOrder(ctx context.Context, id string, lock bool) (domain.ExitOrder, error) {
	order, err := s.repo.ExitOrder(ctx, id, lock)
	if err != nil {
		return order, err
	}
	if order.StoreID != s.cfg.StoreID {
		return order, domain.ErrExitStore
	}
	if order.Status != domain.StatusPaid || order.PaidAt == nil {
		return order, domain.ErrExitUnpaid
	}
	return order, nil
}

func (s *ExitService) available(ctx context.Context, id string) (time.Time, error) {
	now, confirmed, err := s.repo.ExitState(ctx, id)
	if err != nil {
		return time.Time{}, err
	}
	if confirmed != nil {
		return time.Time{}, &domain.ExitConfirmed{At: *confirmed}
	}
	return now, nil
}

func (s *ExitService) ServerTime(ctx context.Context) (time.Time, error) {
	return s.repo.ServerTime(ctx)
}

// RescanTime reads current eligibility only. A recorded mismatch can still
// be replayed after a different scan confirms the same order.
func (s *ExitService) RescanTime(ctx context.Context, token string) (time.Time, error) {
	claims, err := exitqr.VerifyScanToken(token, s.cfg.SigningSecret)
	if err != nil {
		return time.Time{}, domain.ErrExitRequest
	}
	if claims.StoreID != s.cfg.StoreID {
		return time.Time{}, domain.ErrExitStore
	}
	order, err := s.paidOrder(ctx, claims.OrderID, false)
	if err != nil {
		return time.Time{}, err
	}
	now, err := s.available(ctx, claims.OrderID)
	if err != nil {
		return time.Time{}, err
	}
	if !now.Before(order.PaidAt.Add(s.cfg.QRTTL)) {
		return time.Time{}, domain.ErrExitExpired
	}
	return now, nil
}

func (s *ExitService) Preview(ctx context.Context, qr string) (*domain.ExitPreview, error) {
	id, paidAt, err := exitqr.VerifyExitToken(qr, s.cfg.SigningSecret)
	if err != nil || strings.ContainsRune(id, 0) {
		return nil, domain.ErrExitQR
	}
	order, err := s.paidOrder(ctx, id, false)
	if err != nil {
		return nil, err
	}
	if !paidAt.Equal(order.PaidAt.Truncate(time.Second)) {
		return nil, domain.ErrExitQR
	}
	limit, err := s.scanLimit(ctx, id)
	if err != nil {
		return nil, err
	}
	// Check expiry and start the scan window after the potentially slow item count.
	now, err := s.available(ctx, id)
	if err != nil {
		return nil, err
	}
	expiry := order.PaidAt.UTC().Add(s.cfg.QRTTL)
	if !now.Before(expiry) {
		return nil, domain.ErrExitExpired
	}
	return &domain.ExitPreview{OrderID: id, ExpiresAt: expiry, ServerTime: now, MaxItems: limit}, nil
}

func (s *ExitService) Start(ctx context.Context, key, qr string) (*domain.ScanStart, error) {
	if !uuidV4.MatchString(key) {
		return nil, domain.ErrExitRequest
	}
	preview, err := s.Preview(ctx, qr)
	if err != nil {
		return nil, err
	}
	now := preview.ServerTime
	deadline := now.Add(s.cfg.ScanMaxDuration)
	token, err := exitqr.SignScanToken(exitqr.ScanClaims{
		OrderID: preview.OrderID, StoreID: s.cfg.StoreID, Key: strings.ToLower(key), StartedAt: now, FinishBy: deadline,
	}, s.cfg.SigningSecret)
	if err != nil {
		return nil, err
	}
	return &domain.ScanStart{Token: token, StartedAt: now, FinishBy: deadline, MaxItems: preview.MaxItems}, nil
}

func normalizeScans(scans []string) ([]string, error) {
	if len(scans) == 0 {
		return nil, domain.ErrExitRequest
	}
	normalized := make([]string, len(scans))
	for i, raw := range scans {
		code := strings.TrimSpace(raw)
		if code == "" || strings.ContainsRune(code, 0) || !utf8.ValidString(code) ||
			utf8.RuneCountInString(code) > domain.MaxBarcodeChars || exitqr.LooksLikeExitPayload(code) {
			return nil, domain.ErrExitRequest
		}
		normalized[i] = code
	}
	return normalized, nil
}

func compareExitItems(items []domain.ComparisonRow) string {
	result := domain.ExitMatch
	for i := range items {
		row := &items[i]
		row.Delta = row.Scanned - row.Expected
		switch {
		case row.Delta == 0:
			row.Status = domain.ExitMatch
			continue
		case row.Delta < 0:
			row.Status = domain.ExitMissing
		case row.Expected == 0:
			row.Status = domain.ExitUnexpected
		default:
			row.Status = domain.ExitExcess
		}
		result = domain.ExitMismatch
	}
	return result
}

// Finish returns the original attempt on a retry, even after the scan deadline.
func (s *ExitService) Finish(ctx context.Context, key, token string, scans []string) (*domain.ExitAttempt, bool, error) {
	if !uuidV4.MatchString(key) {
		return nil, false, domain.ErrExitRequest
	}
	key = strings.ToLower(key)
	claims, err := exitqr.VerifyScanToken(token, s.cfg.SigningSecret)
	if err != nil || claims.Key != key {
		return nil, false, domain.ErrExitRequest
	}
	if claims.StoreID != s.cfg.StoreID {
		return nil, false, domain.ErrExitStore
	}
	codes, err := normalizeScans(scans)
	if err != nil {
		return nil, false, err
	}

	txCtx, cancel := context.WithTimeout(ctx, s.cfg.TxTimeout)
	defer cancel()
	var attempt *domain.ExitAttempt
	var replay bool
	err = s.tx.ExecTx(txCtx, func(ctx context.Context) error {
		var err error
		attempt, replay, err = s.finishLocked(ctx, claims, codes)
		return err
	})
	if err != nil {
		if txCtx.Err() == context.DeadlineExceeded {
			return nil, false, domain.ErrExitUnavailable
		}
		return nil, false, err
	}
	return attempt, replay, nil
}

func (s *ExitService) finishLocked(ctx context.Context, claims exitqr.ScanClaims, codes []string) (*domain.ExitAttempt, bool, error) {
	order, err := s.paidOrder(ctx, claims.OrderID, true)
	if err != nil {
		return nil, false, err
	}
	// A saved result takes precedence over the current limit, confirmation and expiry.
	saved, err := s.repo.FindAttempt(ctx, claims.Key)
	if err != nil {
		return nil, false, err
	}
	if saved != nil {
		return validateReplay(saved, order.ID, codes)
	}
	if err := s.checkScanLimit(ctx, order.ID, len(codes)); err != nil {
		return nil, false, err
	}
	attempt, err := s.recordAttempt(ctx, claims, codes)
	return attempt, false, err
}

func validateReplay(saved *domain.ExitAttempt, orderID string, codes []string) (*domain.ExitAttempt, bool, error) {
	if saved.OrderID != orderID || !slices.Equal(saved.Barcodes, codes) {
		return nil, false, domain.ErrExitConflict
	}
	return saved, true, nil
}

func (s *ExitService) scanLimit(ctx context.Context, orderID string) (int, error) {
	// A lower checkout limit must not block a previously paid order.
	paid, err := s.repo.PaidUnitCount(ctx, orderID)
	return max(s.cfg.MaxScanItems, paid), err
}

func (s *ExitService) checkScanLimit(ctx context.Context, orderID string, count int) error {
	if count <= s.cfg.MaxScanItems {
		return nil
	}
	limit, err := s.scanLimit(ctx, orderID)
	if err != nil {
		return err
	}
	if count > limit {
		return &domain.ExitScanLimitError{Limit: limit}
	}
	return nil
}

func (s *ExitService) recordAttempt(ctx context.Context, claims exitqr.ScanClaims, codes []string) (*domain.ExitAttempt, error) {
	now, err := s.available(ctx, claims.OrderID)
	if err != nil {
		return nil, err
	}
	if !now.Before(claims.FinishBy) {
		return nil, domain.ErrScanDeadline
	}
	items, err := s.repo.ItemCounts(ctx, claims.OrderID, codes)
	if err != nil {
		return nil, err
	}
	attempt := &domain.ExitAttempt{
		OrderID: claims.OrderID, Barcodes: codes, Comparison: items, Result: compareExitItems(items),
	}
	if err := s.repo.InsertAttempt(ctx, claims.Key, attempt); err != nil {
		return nil, err
	}
	return attempt, nil
}
