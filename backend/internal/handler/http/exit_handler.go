package http

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"smart-self-checkout/internal/domain"
)

const (
	actionStart  = "start"
	actionFinish = "finish"
)

type PreviewRequest struct {
	QR string `json:"exit_qr_payload"`
}

type VerifyRequest struct {
	Action   string   `json:"action"`
	QR       string   `json:"exit_qr_payload"`
	Token    string   `json:"scan_token"`
	Barcodes []string `json:"scanned_barcodes"`
}

type ExitService interface {
	RescanTime(context.Context, string) (time.Time, error)
	ServerTime(context.Context) (time.Time, error)
	Products(context.Context) ([]domain.ExitProduct, error)
	Preview(context.Context, string) (*domain.ExitPreview, error)
	Start(context.Context, string, string) (*domain.ScanStart, error)
	Finish(context.Context, string, string, []string) (*domain.ExitAttempt, bool, error)
}

type ExitHandler struct{ service ExitService }

func NewExitHandler(s ExitService) *ExitHandler { return &ExitHandler{service: s} }

func setScanLimit(w http.ResponseWriter, limit int) {
	setScanHeader(w, "X-Exit-Max-Scan-Items", strconv.Itoa(limit))
}

func setScanHeader(w http.ResponseWriter, header, value string) {
	w.Header().Set(header, value)
	w.Header().Add("Access-Control-Expose-Headers", header)
}

func respondExitError(w http.ResponseWriter, err error) {
	var confirmed *domain.ExitConfirmed
	var overLimit *domain.ExitScanLimitError
	switch {
	case errors.As(err, &confirmed):
		RespondJSON(w, http.StatusConflict, struct {
			Error       string    `json:"error"`
			ConfirmedAt time.Time `json:"confirmed_at"`
		}{confirmed.Error(), confirmed.At})
	case errors.Is(err, domain.ErrExitRequest):
		if errors.As(err, &overLimit) {
			setScanLimit(w, overLimit.Limit)
		}
		RespondError(w, http.StatusBadRequest, domain.ErrExitRequest.Error())
	case errors.Is(err, domain.ErrExitStore):
		RespondError(w, http.StatusForbidden, domain.ErrExitStore.Error())
	case errors.Is(err, domain.ErrExitConflict):
		RespondError(w, http.StatusConflict, domain.ErrExitConflict.Error())
	case errors.Is(err, domain.ErrExitExpired), errors.Is(err, domain.ErrScanDeadline):
		RespondError(w, http.StatusGone, err.Error())
	case errors.Is(err, domain.ErrExitQR), errors.Is(err, domain.ErrExitUnpaid):
		RespondError(w, http.StatusUnprocessableEntity, err.Error())
	case errors.Is(err, domain.ErrExitUnavailable), errors.Is(err, context.DeadlineExceeded):
		RespondError(w, http.StatusServiceUnavailable, domain.ErrExitUnavailable.Error())
	default:
		RespondError(w, http.StatusInternalServerError, "INTERNAL_ERROR")
	}
}

func decodeExit(w http.ResponseWriter, r *http.Request, request any) bool {
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, MaxJSONPayloadBytes))
	dec.DisallowUnknownFields()
	return dec.Decode(request) == nil && dec.Decode(&struct{}{}) == io.EOF
}

func setServerTime(w http.ResponseWriter, now time.Time) {
	w.Header().Set("Cache-Control", "no-store")
	setScanHeader(w, "X-Exit-Server-Time", now.UTC().Format(time.RFC3339Nano))
}

// A HEAD request samples the same database clock without fetching the catalog or a receipt.
func (h *ExitHandler) HeadProducts(w http.ResponseWriter, r *http.Request) {
	now, err := h.service.ServerTime(r.Context())
	if err != nil {
		respondExitError(w, err)
		return
	}
	setServerTime(w, now)
	w.WriteHeader(http.StatusOK)
}

func (h *ExitHandler) Products(w http.ResponseWriter, r *http.Request) {
	items, err := h.service.Products(r.Context())
	if err != nil {
		respondExitError(w, err)
		return
	}
	RespondJSON(w, http.StatusOK, map[string][]domain.ExitProduct{"items": items})
}

func (h *ExitHandler) Preview(w http.ResponseWriter, r *http.Request) {
	var req PreviewRequest
	if !decodeExit(w, r, &req) || strings.TrimSpace(req.QR) == "" {
		respondExitError(w, domain.ErrExitRequest)
		return
	}
	preview, err := h.service.Preview(r.Context(), req.QR)
	if err != nil {
		respondExitError(w, err)
		return
	}
	setScanLimit(w, preview.MaxItems)
	setServerTime(w, preview.ServerTime)
	RespondJSON(w, http.StatusOK, preview)
}

// Check the original signed scan without submitting another preview or attempt.
func (h *ExitHandler) HeadVerify(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	scheme, token, ok := strings.Cut(r.Header.Get("Authorization"), " ")
	if !ok || !strings.EqualFold(scheme, "Bearer") || token == "" {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	now, err := h.service.RescanTime(r.Context(), token)
	if err != nil {
		var confirmed *domain.ExitConfirmed
		switch {
		case errors.As(err, &confirmed):
			setScanHeader(w, "X-Exit-Error", confirmed.Error())
			w.WriteHeader(http.StatusConflict)
		case errors.Is(err, domain.ErrExitExpired):
			setScanHeader(w, "X-Exit-Error", domain.ErrExitExpired.Error())
			w.WriteHeader(http.StatusGone)
		default:
			respondExitError(w, err)
		}
		return
	}
	setServerTime(w, now)
	w.WriteHeader(http.StatusOK)
}

func (h *ExitHandler) Verify(w http.ResponseWriter, r *http.Request) {
	var req VerifyRequest
	keys := r.Header.Values("Idempotency-Key")
	if len(keys) != 1 || !decodeExit(w, r, &req) {
		respondExitError(w, domain.ErrExitRequest)
		return
	}
	var result any
	var err error
	status := http.StatusOK
	switch {
	case req.Action == actionStart && strings.TrimSpace(req.QR) != "" && req.Token == "" && req.Barcodes == nil:
		start, startErr := h.service.Start(r.Context(), keys[0], req.QR)
		if startErr != nil {
			respondExitError(w, startErr)
			return
		}
		setScanLimit(w, start.MaxItems)
		setScanHeader(w, "X-Exit-Scan-Started-At", start.StartedAt.UTC().Format(time.RFC3339Nano))
		result = start
	case req.Action == actionFinish && req.QR == "" && req.Token != "" && len(req.Barcodes) > 0:
		var replay bool
		result, replay, err = h.service.Finish(r.Context(), keys[0], req.Token, req.Barcodes)
		if !replay {
			status = http.StatusCreated
		}
	default:
		err = domain.ErrExitRequest
	}
	if err != nil {
		respondExitError(w, err)
		return
	}
	setScanHeader(w, "Allow", "POST, HEAD, OPTIONS")
	RespondJSON(w, status, result)
}
