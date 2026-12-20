package http

import (
	"net/http"
	"strings"

	"smart-self-checkout/internal/domain"
)

type CartHandler struct {
	cartService CartService
}

func NewCartHandler(cartService CartService) *CartHandler {
	return &CartHandler{cartService: cartService}
}

type CreateCartRequest struct {
	StoreID string `json:"store_id"`
}

type AddItemRequest struct {
	Barcode  string `json:"barcode"`
	Quantity int    `json:"quantity"`
}

type UpdateItemRequest struct {
	Quantity *int `json:"quantity"`
}

// POST /carts
func (h *CartHandler) CreateCart(w http.ResponseWriter, r *http.Request) {
	var req CreateCartRequest
	if !decodeJSON(w, r, &req, true, "Invalid JSON payload") {
		return
	}

	cart, err := h.cartService.CreateCart(r.Context(), req.StoreID)
	if err != nil {
		MapDomainError(w, err)
		return
	}

	RespondJSON(w, http.StatusCreated, cart)
}

// POST /carts/{id}/items
func (h *CartHandler) AddItem(w http.ResponseWriter, r *http.Request) {
	cartID, ok := requireURLParam(w, r, "id", "cart_id is required")
	if !ok {
		return
	}
	var req AddItemRequest
	if !decodeJSON(w, r, &req, false, "Invalid request payload. 'barcode' is required.") {
		return
	}
	req.Barcode = strings.TrimSpace(req.Barcode)
	if req.Barcode == "" {
		RespondError(w, http.StatusBadRequest, "Invalid request payload. 'barcode' is required.")
		return
	}

	summary, err := h.cartService.AddItem(r.Context(), cartID, req.Barcode, req.Quantity)
	if err != nil {
		MapDomainError(w, err)
		return
	}

	RespondJSON(w, http.StatusOK, summary)
}

// PATCH /carts/{id}/items/{barcode}
func (h *CartHandler) UpdateItem(w http.ResponseWriter, r *http.Request) {
	cartID, ok := requireURLParam(w, r, "id", "cart_id and barcode are required")
	if !ok {
		return
	}
	barcode, ok := requireURLParam(w, r, "barcode", "cart_id and barcode are required")
	if !ok {
		return
	}

	var req UpdateItemRequest
	if !decodeJSON(w, r, &req, false, "Invalid request payload") {
		return
	}

	if req.Quantity == nil {
		RespondError(w, http.StatusBadRequest, "quantity is required")
		return
	}
	summary, err := h.cartService.UpdateItemQuantity(r.Context(), cartID, barcode, *req.Quantity)
	if err != nil {
		MapDomainError(w, err)
		return
	}

	RespondJSON(w, http.StatusOK, summary)
}

// DELETE /carts/{id}/items/{barcode}
func (h *CartHandler) RemoveItem(w http.ResponseWriter, r *http.Request) {
	cartID, ok := requireURLParam(w, r, "id", "cart_id and barcode are required")
	if !ok {
		return
	}
	barcode, ok := requireURLParam(w, r, "barcode", "cart_id and barcode are required")
	if !ok {
		return
	}

	summary, err := h.cartService.RemoveItem(r.Context(), cartID, barcode)
	if err != nil {
		MapDomainError(w, err)
		return
	}

	RespondJSON(w, http.StatusOK, summary)
}

// DELETE /carts/{id}
func (h *CartHandler) AbandonCart(w http.ResponseWriter, r *http.Request) {
	cartID, ok := requireURLParam(w, r, "id", "cart_id is required")
	if !ok {
		return
	}

	if err := h.cartService.AbandonCart(r.Context(), cartID); err != nil {
		MapDomainError(w, err)
		return
	}

	RespondJSON(w, http.StatusOK, map[string]string{
		"cart_id": cartID,
		"status":  string(domain.CartStatusAbandoned),
	})
}
