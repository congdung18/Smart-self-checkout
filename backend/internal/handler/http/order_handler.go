package http

import (
	"net/http"
	"strings"

	"smart-self-checkout/internal/domain"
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
	var req CheckoutRequest
	if !decodeJSON(w, r, &req, false, "cart_id is required") {
		return
	}
	req.CartID = strings.TrimSpace(req.CartID)
	if req.CartID == "" {
		RespondError(w, http.StatusBadRequest, "cart_id is required")
		return
	}

	idempHeaders := r.Header.Values("Idempotency-Key")
	if len(idempHeaders) > 1 {
		RespondError(w, http.StatusBadRequest, "duplicate Idempotency-Key header")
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
	orderID, ok := requireURLParam(w, r, "id", "order_id is required")
	if !ok {
		return
	}
	statusResp, err := h.orderService.GetStatus(r.Context(), orderID)
	if err != nil {
		MapDomainError(w, err)
		return
	}

	RespondJSON(w, http.StatusOK, statusResp)
}

// POST /orders/{id}/cancel
func (h *OrderHandler) CancelOrder(w http.ResponseWriter, r *http.Request) {
	orderID, ok := requireURLParam(w, r, "id", "order_id is required")
	if !ok {
		return
	}
	if err := h.orderService.CancelOrder(r.Context(), orderID); err != nil {
		MapDomainError(w, err)
		return
	}

	RespondJSON(w, http.StatusOK, map[string]string{
		"order_id": orderID,
		"status":   string(domain.StatusCancelled),
	})
}

// POST /orders/{id}/pay (Classroom demo bypass)
func (h *OrderHandler) Pay(w http.ResponseWriter, r *http.Request) {
	orderID, ok := requireURLParam(w, r, "id", "order_id is required")
	if !ok {
		return
	}

	var req PaySimulatedRequest
	if !decodeJSON(w, r, &req, true, "Invalid request payload") {
		return
	}
	if provider := strings.TrimSpace(req.Provider); provider != "" && !strings.EqualFold(provider, domain.ProviderSimulated) {
		RespondError(w, http.StatusBadRequest, "unsupported simulated payment provider")
		return
	}

	statusResp, err := h.orderService.SimulatePayment(r.Context(), orderID)
	if err != nil {
		MapDomainError(w, err)
		return
	}

	RespondJSON(w, http.StatusOK, statusResp)
}
