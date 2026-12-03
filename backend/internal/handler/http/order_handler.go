package http

import (
	"encoding/json"
	"net/http"

	"github.com/go-chi/chi/v5"
)

type OrderHandler struct {
	orderService OrderService
}

func NewOrderHandler(orderService OrderService) *OrderHandler {
	return &OrderHandler{orderService: orderService}
}

type CheckoutRequest struct {
	CartID string `json:"cart_id"`
}

type PaySimulatedRequest struct {
	Provider string `json:"provider"`
}

// POST /orders/checkout
func (h *OrderHandler) Checkout(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, MaxJSONPayloadBytes)
	var req CheckoutRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.CartID == "" {
		RespondError(w, http.StatusBadRequest, "cart_id is required")
		return
	}

	idempotencyKey := r.Header.Get("Idempotency-Key")
	result, err := h.orderService.Checkout(r.Context(), req.CartID, idempotencyKey)
	if err != nil {
		MapDomainError(w, err)
		return
	}

	statusCode := http.StatusCreated
	if result.IsReplay {
		statusCode = http.StatusOK
	}
	RespondJSON(w, statusCode, result)
}

// GET /orders/{id}/status
func (h *OrderHandler) GetStatus(w http.ResponseWriter, r *http.Request) {
	orderID := chi.URLParam(r, "id")
	statusResp, err := h.orderService.GetStatus(r.Context(), orderID)
	if err != nil {
		MapDomainError(w, err)
		return
	}

	RespondJSON(w, http.StatusOK, statusResp)
}

// POST /orders/{id}/cancel
func (h *OrderHandler) CancelOrder(w http.ResponseWriter, r *http.Request) {
	orderID := chi.URLParam(r, "id")
	if err := h.orderService.CancelOrder(r.Context(), orderID); err != nil {
		MapDomainError(w, err)
		return
	}

	RespondJSON(w, http.StatusOK, map[string]string{
		"order_id": orderID,
		"status":   "CANCELLED",
	})
}

// POST /orders/{id}/pay (Classroom demo bypass)
func (h *OrderHandler) Pay(w http.ResponseWriter, r *http.Request) {
	orderID := chi.URLParam(r, "id")

	r.Body = http.MaxBytesReader(w, r.Body, MaxJSONPayloadBytes)
	var req PaySimulatedRequest
	_ = json.NewDecoder(r.Body).Decode(&req)

	statusResp, err := h.orderService.SimulatePayment(r.Context(), orderID)
	if err != nil {
		MapDomainError(w, err)
		return
	}

	RespondJSON(w, http.StatusOK, statusResp)
}
