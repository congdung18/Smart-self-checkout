package http

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"

	"github.com/go-chi/chi/v5"
)

const MaxJSONPayloadBytes = 1 << 20 // 1 MB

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
	Quantity int `json:"quantity"`
}

// POST /carts
func (h *CartHandler) CreateCart(w http.ResponseWriter, r *http.Request) {
	var req CreateCartRequest
	if r.Body != nil {
		r.Body = http.MaxBytesReader(w, r.Body, MaxJSONPayloadBytes)
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil && !errors.Is(err, io.EOF) {
			RespondError(w, http.StatusBadRequest, "Invalid JSON payload")
			return
		}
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
	cartID := chi.URLParam(r, "id")
	r.Body = http.MaxBytesReader(w, r.Body, MaxJSONPayloadBytes)
	var req AddItemRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.Barcode == "" {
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
	cartID := chi.URLParam(r, "id")
	barcode := chi.URLParam(r, "barcode")

	r.Body = http.MaxBytesReader(w, r.Body, MaxJSONPayloadBytes)
	var req UpdateItemRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		RespondError(w, http.StatusBadRequest, "Invalid request payload")
		return
	}

	summary, err := h.cartService.UpdateItemQuantity(r.Context(), cartID, barcode, req.Quantity)
	if err != nil {
		MapDomainError(w, err)
		return
	}

	RespondJSON(w, http.StatusOK, summary)
}

// DELETE /carts/{id}/items/{barcode}
func (h *CartHandler) RemoveItem(w http.ResponseWriter, r *http.Request) {
	cartID := chi.URLParam(r, "id")
	barcode := chi.URLParam(r, "barcode")

	summary, err := h.cartService.RemoveItem(r.Context(), cartID, barcode)
	if err != nil {
		MapDomainError(w, err)
		return
	}

	RespondJSON(w, http.StatusOK, summary)
}

// DELETE /carts/{id}
func (h *CartHandler) AbandonCart(w http.ResponseWriter, r *http.Request) {
	cartID := chi.URLParam(r, "id")

	if err := h.cartService.AbandonCart(r.Context(), cartID); err != nil {
		MapDomainError(w, err)
		return
	}

	RespondJSON(w, http.StatusOK, map[string]string{
		"cart_id": cartID,
		"status":  "ABANDONED",
	})
}
