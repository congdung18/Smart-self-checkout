package http

import (
	"encoding/json"
	"errors"
	"io"
	"log"
	"net/http"
	"strings"

	"github.com/go-chi/chi/v5"
	"smart-self-checkout/internal/config"
	"smart-self-checkout/internal/domain"
)

const MaxJSONPayloadBytes = config.MaxJSONPayloadBytes

type ErrorResponse struct {
	Error string `json:"error"`
}

func RespondJSON(w http.ResponseWriter, statusCode int, data any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(statusCode)
	if data != nil {
		_ = json.NewEncoder(w).Encode(data)
	}
}

func RespondError(w http.ResponseWriter, statusCode int, message string) {
	RespondJSON(w, statusCode, ErrorResponse{Error: message})
}

// DecodeJSONStrict giải mã đúng một JSON object và từ chối dữ liệu thừa phía sau
func DecodeJSONStrict(w http.ResponseWriter, r *http.Request, dst any, allowEmpty bool) error {
	if r.Body == nil {
		if allowEmpty {
			return nil
		}
		return io.EOF
	}
	r.Body = http.MaxBytesReader(w, r.Body, MaxJSONPayloadBytes)
	dec := json.NewDecoder(r.Body)
	if err := dec.Decode(dst); err != nil {
		if allowEmpty && errors.Is(err, io.EOF) {
			return nil
		}
		return err
	}
	if err := dec.Decode(&struct{}{}); !errors.Is(err, io.EOF) {
		return errors.New("unexpected trailing JSON data")
	}
	return nil
}

func requireURLParam(w http.ResponseWriter, r *http.Request, key, errMsg string) (string, bool) {
	val := strings.TrimSpace(chi.URLParam(r, key))
	if val == "" {
		RespondError(w, http.StatusBadRequest, errMsg)
		return "", false
	}
	return val, true
}

func decodeJSON(w http.ResponseWriter, r *http.Request, dst any, allowEmpty bool, errMsg string) bool {
	if err := DecodeJSONStrict(w, r, dst, allowEmpty); err != nil {
		RespondError(w, http.StatusBadRequest, errMsg)
		return false
	}
	return true
}

func MapDomainError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, domain.ErrExitStore):
		RespondError(w, http.StatusForbidden, domain.ErrExitStore.Error())
	case errors.Is(err, domain.ErrNotFound),
		errors.Is(err, domain.ErrCartNotFound),
		errors.Is(err, domain.ErrProductNotFound),
		errors.Is(err, domain.ErrOrderNotFound):
		RespondError(w, http.StatusNotFound, err.Error())
	case errors.Is(err, domain.ErrCartEmpty),
		errors.Is(err, domain.ErrCartItemLimit),
		errors.Is(err, domain.ErrProductInactive),
		errors.Is(err, domain.ErrReservedBarcode),
		errors.Is(err, domain.ErrCartAbandoned),
		errors.Is(err, domain.ErrCartCheckedOut),
		errors.Is(err, domain.ErrInvalidAmount),
		errors.Is(err, domain.ErrInvalidIdempotencyKey),
		errors.Is(err, domain.ErrCartOverflow),
		errors.Is(err, domain.ErrInvalidStoreID),
		errors.Is(err, domain.ErrInvalidTransactionID):
		RespondError(w, http.StatusBadRequest, err.Error())
	case errors.Is(err, domain.ErrOrderExpired):
		RespondError(w, http.StatusGone, err.Error())
	case errors.Is(err, domain.ErrInvalidOrderState),
		errors.Is(err, domain.ErrOrderAlreadyPaid),
		errors.Is(err, domain.ErrDuplicateCallback),
		errors.Is(err, domain.ErrIdempotencyKeyConflict):
		RespondError(w, http.StatusConflict, err.Error())
	case errors.Is(err, domain.ErrInvalidSignature):
		RespondError(w, http.StatusUnauthorized, err.Error())
	default:
		log.Printf("[INTERNAL SERVER ERROR] %v", err)
		RespondError(w, http.StatusInternalServerError, "Internal Server Error")
	}
}
