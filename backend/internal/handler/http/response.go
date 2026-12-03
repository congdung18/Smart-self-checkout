package http

import (
	"encoding/json"
	"errors"
	"log"
	"net/http"

	"smart-self-checkout/internal/domain"
)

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

func MapDomainError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, domain.ErrNotFound),
		errors.Is(err, domain.ErrCartNotFound),
		errors.Is(err, domain.ErrProductNotFound),
		errors.Is(err, domain.ErrOrderNotFound):
		RespondError(w, http.StatusNotFound, err.Error())
	case errors.Is(err, domain.ErrCartEmpty),
		errors.Is(err, domain.ErrProductInactive),
		errors.Is(err, domain.ErrCartAbandoned),
		errors.Is(err, domain.ErrCartCheckedOut),
		errors.Is(err, domain.ErrInvalidAmount),
		errors.Is(err, domain.ErrInvalidIdempotencyKey):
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
