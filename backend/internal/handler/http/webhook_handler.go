package http

import (
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"unicode/utf8"

	"smart-self-checkout/internal/domain"
	"smart-self-checkout/internal/service"
)

type WebhookHandler struct {
	paymentService PaymentService
}

func NewWebhookHandler(paymentService PaymentService) *WebhookHandler {
	return &WebhookHandler{paymentService: paymentService}
}

const MaxWebhookPayloadBytes = 64 * 1024 // 64 KB

// POST /webhooks/payment
func (h *WebhookHandler) HandlePaymentWebhook(w http.ResponseWriter, r *http.Request) {
	signature := r.Header.Get("X-Signature")
	if signature == "" {
		RespondError(w, http.StatusUnauthorized, "Missing X-Signature header")
		return
	}

	r.Body = http.MaxBytesReader(w, r.Body, MaxWebhookPayloadBytes)
	bodyBytes, err := io.ReadAll(r.Body)
	if err != nil {
		RespondError(w, http.StatusRequestEntityTooLarge, "Request payload too large or cannot read body")
		return
	}

	if !h.paymentService.VerifySignature(bodyBytes, signature) {
		MapDomainError(w, domain.ErrInvalidSignature)
		return
	}

	var payload service.WebhookPayload
	if err := json.Unmarshal(bodyBytes, &payload); err != nil {
		RespondError(w, http.StatusBadRequest, "Invalid JSON payload")
		return
	}

	payload.OrderID = strings.TrimSpace(payload.OrderID)
	payload.TransactionID = strings.TrimSpace(payload.TransactionID)
	if payload.OrderID == "" || payload.TransactionID == "" || payload.Amount < 0 {
		RespondError(w, http.StatusBadRequest, "order_id, transaction_id and valid amount are required")
		return
	}
	if utf8.RuneCountInString(payload.TransactionID) > domain.DefaultMaxTransactionIDLen {
		MapDomainError(w, domain.ErrInvalidTransactionID)
		return
	}

	exitToken, err := h.paymentService.ProcessWebhook(r.Context(), payload)
	if err != nil {
		MapDomainError(w, err)
		return
	}

	RespondJSON(w, http.StatusOK, map[string]any{
		"status":          domain.PaymentStatusSuccess,
		"order_id":        payload.OrderID,
		"exit_qr_payload": exitToken,
	})
}
