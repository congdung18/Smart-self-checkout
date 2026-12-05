package tests_test

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
	"time"
)

type stubProduct struct {
	Barcode  string
	Name     string
	Price    int
	Stock    int
	ImageURL string
	IsActive bool
}

type stubCart struct {
	ID      string
	StoreID string
	Status  string
	Items   map[string]int // barcode -> qty
}

type stubOrder struct {
	ID          string
	CartID      string
	TotalAmount int
	Status      string
	CreatedAt   time.Time
	PaidAt      *time.Time
	ExpiresAt   time.Time
	ExitQR      string
}

// newContractStubServer creates a thread-safe in-memory HTTP server strictly mounted under /api/v1
// for running [Contract] tests before backend/ is merged.
func newContractStubServer(t *testing.T) *httptest.Server {
	t.Helper()

	var mu sync.Mutex
	seq := 0

	products := map[string]*stubProduct{
		"89345601":      {Barcode: "89345601", Name: "Coca-Cola Can 330ml", Price: 10000, Stock: 50, ImageURL: "https://placehold.co/300x300?text=Coca-Cola", IsActive: true},
		"89345602":      {Barcode: "89345602", Name: "Aquafina Water 500ml", Price: 5000, Stock: 100, ImageURL: "https://placehold.co/300x300?text=Aquafina", IsActive: true},
		"89345603":      {Barcode: "89345603", Name: "Oishi Crab Snack 40g", Price: 7000, Stock: 40, ImageURL: "https://placehold.co/300x300?text=Oishi", IsActive: true},
		"89345604":      {Barcode: "89345604", Name: "Milo UHT Milk 180ml", Price: 8000, Stock: 60, ImageURL: "https://placehold.co/300x300?text=Milo", IsActive: true},
		"89345605":      {Barcode: "89345605", Name: "Hao Hao Noodles 75g", Price: 4500, Stock: 120, ImageURL: "https://placehold.co/300x300?text=HaoHao", IsActive: true},
		"8934588012112": {Barcode: "8934588012112", Name: "Trà Xanh Không Độ 455ml", Price: 10000, Stock: 100, ImageURL: "https://example.com/tra-xanh.jpg", IsActive: true},
		"8935001701111": {Barcode: "8935001701111", Name: "Nước Ngọt Coca Cola 320ml", Price: 11000, Stock: 150, ImageURL: "https://example.com/coca.jpg", IsActive: true},
		"8934563138164": {Barcode: "8934563138164", Name: "Snack Khoai Tây O'Star Kim Chi 63g", Price: 15000, Stock: 80, ImageURL: "https://example.com/ostar.jpg", IsActive: true},
		"8934563188169": {Barcode: "8934563188169", Name: "Mì Hảo Hảo Tôm Chua Cay 75g", Price: 4500, Stock: 200, ImageURL: "https://example.com/hao-hao.jpg", IsActive: true},
		"8936036010021": {Barcode: "8936036010021", Name: "Nước Khoáng Lavie 500ml", Price: 6000, Stock: 120, ImageURL: "https://example.com/lavie.jpg", IsActive: true},
	}
	carts := make(map[string]*stubCart)
	orders := make(map[string]*stubOrder)
	idempOrders := make(map[string]string) // cartID|idempotencyKey -> orderID
	processedTxns := make(map[string]bool)

	buildCartSummary := func(c *stubCart) CartResponse {
		items := make([]CartItem, 0, len(c.Items))
		total := 0
		for barcode, qty := range c.Items {
			p := products[barcode]
			sub := p.Price * qty
			total += sub
			items = append(items, CartItem{
				CartID:    c.ID,
				Barcode:   p.Barcode,
				Name:      p.Name,
				UnitPrice: p.Price,
				Quantity:  qty,
				Subtotal:  sub,
				ImageURL:  p.ImageURL,
			})
		}
		return CartResponse{
			CartID:      c.ID,
			StoreID:     c.StoreID,
			Status:      c.Status,
			Items:       items,
			TotalAmount: total,
		}
	}

	makeExitToken := func(orderID string, paidAt time.Time) string {
		secret := ""
		for _, k := range []string{"EXIT_QR_SIGNING_SECRET", "WEBHOOK_HMAC_SECRET", "HMAC_SECRET"} {
			if v := os.Getenv(k); v != "" {
				secret = v
				break
			}
		}
		ts := paidAt.UTC().Format(time.RFC3339)
		unsigned := "EXIT|" + orderID + "|" + ts
		mac := hmac.New(sha256.New, []byte(secret))
		mac.Write([]byte(unsigned))
		sig := hex.EncodeToString(mac.Sum(nil))[:16]
		return unsigned + "|" + sig
	}

	writeJSON := func(w http.ResponseWriter, code int, v any) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(code)
		_ = json.NewEncoder(w).Encode(v)
	}

	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasPrefix(r.URL.Path, "/api/v1/") {
			writeJSON(w, http.StatusNotFound, ErrorResponse{Error: "endpoint not found"})
			return
		}
		path := strings.TrimPrefix(r.URL.Path, "/api/v1")

		// POST /carts
		if r.Method == http.MethodPost && path == "/carts" {
			var req CreateCartRequest
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
				writeJSON(w, http.StatusBadRequest, ErrorResponse{Error: "Invalid JSON payload"})
				return
			}
			if req.StoreID == "" {
				req.StoreID = testStoreID
			}
			mu.Lock()
			seq++
			id := fmt.Sprintf("CRT-stub-%04d", seq)
			c := &stubCart{ID: id, StoreID: req.StoreID, Status: "ACTIVE", Items: make(map[string]int)}
			carts[id] = c
			summary := buildCartSummary(c)
			mu.Unlock()
			writeJSON(w, http.StatusCreated, summary)
			return
		}

		// /carts/{id}...
		if strings.HasPrefix(path, "/carts/") {
			parts := strings.Split(strings.TrimPrefix(path, "/carts/"), "/")
			cartID := parts[0]

			// DELETE /carts/{id}
			if r.Method == http.MethodDelete && len(parts) == 1 {
				mu.Lock()
				c, ok := carts[cartID]
				if !ok {
					mu.Unlock()
					writeJSON(w, http.StatusNotFound, ErrorResponse{Error: "cart not found"})
					return
				}
				if c.Status == "CHECKED_OUT" {
					mu.Unlock()
					writeJSON(w, http.StatusBadRequest, ErrorResponse{Error: "cart already checked out"})
					return
				}
				if c.Status != "ACTIVE" {
					mu.Unlock()
					writeJSON(w, http.StatusBadRequest, ErrorResponse{Error: "cart has been abandoned"})
					return
				}
				c.Status = "ABANDONED"
				mu.Unlock()
				writeJSON(w, http.StatusOK, map[string]string{"status": "ABANDONED"})
				return
			}

			// POST /carts/{id}/items
			if r.Method == http.MethodPost && len(parts) == 2 && parts[1] == "items" {
				var req AddItemRequest
				if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.Barcode == "" {
					writeJSON(w, http.StatusBadRequest, ErrorResponse{Error: "invalid request body"})
					return
				}
				if req.Quantity <= 0 {
					req.Quantity = 1
				}
				mu.Lock()
				p, exists := products[req.Barcode]
				if !exists {
					mu.Unlock()
					writeJSON(w, http.StatusNotFound, ErrorResponse{Error: "product not found"})
					return
				}
				if !p.IsActive {
					mu.Unlock()
					writeJSON(w, http.StatusBadRequest, ErrorResponse{Error: "product is inactive"})
					return
				}
				c, ok := carts[cartID]
				if !ok {
					mu.Unlock()
					writeJSON(w, http.StatusNotFound, ErrorResponse{Error: "cart not found"})
					return
				}
				if c.Status == "CHECKED_OUT" {
					mu.Unlock()
					writeJSON(w, http.StatusBadRequest, ErrorResponse{Error: "cart already checked out"})
					return
				}
				if c.Status != "ACTIVE" {
					mu.Unlock()
					writeJSON(w, http.StatusBadRequest, ErrorResponse{Error: "cart has been abandoned"})
					return
				}
				c.Items[req.Barcode] += req.Quantity
				summary := buildCartSummary(c)
				mu.Unlock()
				writeJSON(w, http.StatusOK, summary)
				return
			}

			// PATCH or DELETE /carts/{id}/items/{barcode}
			if len(parts) == 3 && parts[1] == "items" {
				barcode := parts[2]
				mu.Lock()
				c, ok := carts[cartID]
				if !ok {
					mu.Unlock()
					writeJSON(w, http.StatusNotFound, ErrorResponse{Error: "cart not found"})
					return
				}
				if c.Status == "CHECKED_OUT" {
					mu.Unlock()
					writeJSON(w, http.StatusBadRequest, ErrorResponse{Error: "cart already checked out"})
					return
				}
				if c.Status != "ACTIVE" {
					mu.Unlock()
					writeJSON(w, http.StatusBadRequest, ErrorResponse{Error: "cart has been abandoned"})
					return
				}
				if r.Method == http.MethodDelete {
					delete(c.Items, barcode)
					summary := buildCartSummary(c)
					mu.Unlock()
					writeJSON(w, http.StatusOK, summary)
					return
				}
				if r.Method == http.MethodPatch {
					var req UpdateQtyRequest
					if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
						mu.Unlock()
						writeJSON(w, http.StatusBadRequest, ErrorResponse{Error: "invalid request body"})
						return
					}
					if req.Quantity <= 0 {
						delete(c.Items, barcode)
					} else {
						if _, exists := c.Items[barcode]; !exists {
							mu.Unlock()
							writeJSON(w, http.StatusNotFound, ErrorResponse{Error: "item not in cart"})
							return
						}
						c.Items[barcode] = req.Quantity
					}
					summary := buildCartSummary(c)
					mu.Unlock()
					writeJSON(w, http.StatusOK, summary)
					return
				}
			}
		}

		// POST /orders/checkout
		if r.Method == http.MethodPost && path == "/orders/checkout" {
			var req CheckoutRequest
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.CartID == "" {
				writeJSON(w, http.StatusBadRequest, ErrorResponse{Error: "invalid cart_id"})
				return
			}
			idempKey := r.Header.Get("Idempotency-Key")

			mu.Lock()
			if idempKey != "" {
				if existingOrderID, ok := idempOrders[req.CartID+"|"+idempKey]; ok {
					ord := orders[existingOrderID]
					mu.Unlock()
					writeJSON(w, http.StatusOK, CheckoutResponse{
						OrderID:     ord.ID,
						Status:      ord.Status,
						TotalAmount: ord.TotalAmount,
						VietQR: VietQRInfo{
							QRURL:    "https://img.vietqr.io/image/stub-qr.png?amount=" + fmt.Sprint(ord.TotalAmount),
							DeepLink: "vietqr://pay?order=" + ord.ID,
						},
						ExpiresAt: ord.ExpiresAt,
					})
					return
				}
			}

			c, ok := carts[req.CartID]
			if !ok {
				mu.Unlock()
				writeJSON(w, http.StatusNotFound, ErrorResponse{Error: "cart not found"})
				return
			}
			switch c.Status {
			case "CHECKED_OUT":
				mu.Unlock()
				writeJSON(w, http.StatusBadRequest, ErrorResponse{Error: "cart already checked out"})
				return
			case "ABANDONED":
				mu.Unlock()
				writeJSON(w, http.StatusBadRequest, ErrorResponse{Error: "cart has been abandoned"})
				return
			}
			if len(c.Items) == 0 {
				mu.Unlock()
				writeJSON(w, http.StatusBadRequest, ErrorResponse{Error: "cart is empty"})
				return
			}

			summary := buildCartSummary(c)
			seq++
			now := time.Now().UTC()
			ord := &stubOrder{
				ID:          fmt.Sprintf("ORD-stub-%04d", seq),
				CartID:      c.ID,
				TotalAmount: summary.TotalAmount,
				Status:      "PENDING",
				CreatedAt:   now,
				ExpiresAt:   now.Add(5 * time.Minute),
			}
			orders[ord.ID] = ord
			c.Status = "CHECKED_OUT"
			if idempKey != "" {
				idempOrders[req.CartID+"|"+idempKey] = ord.ID
			}
			mu.Unlock()

			writeJSON(w, http.StatusCreated, CheckoutResponse{
				OrderID:     ord.ID,
				Status:      ord.Status,
				TotalAmount: ord.TotalAmount,
				VietQR: VietQRInfo{
					QRURL:    "https://img.vietqr.io/image/stub-qr.png?amount=" + fmt.Sprint(ord.TotalAmount),
					DeepLink: "vietqr://pay?order=" + ord.ID,
				},
				ExpiresAt: ord.ExpiresAt,
			})
			return
		}

		// /orders/{id}/status | /cancel | /pay
		if strings.HasPrefix(path, "/orders/") {
			parts := strings.Split(strings.TrimPrefix(path, "/orders/"), "/")
			if len(parts) == 2 {
				orderID, action := parts[0], parts[1]
				mu.Lock()
				ord, ok := orders[orderID]
				if !ok {
					mu.Unlock()
					writeJSON(w, http.StatusNotFound, ErrorResponse{Error: "order not found"})
					return
				}

				switch {
				case r.Method == http.MethodGet && action == "status":
					if ord.Status == "PENDING" && time.Now().UTC().After(ord.ExpiresAt) {
						ord.Status = "EXPIRED"
					}
					resp := OrderStatusResponse{OrderID: ord.ID, Status: ord.Status}
					if ord.Status == "PAID" {
						resp.Receipt = &ReceiptInfo{ExitQRPayload: ord.ExitQR}
					}
					mu.Unlock()
					writeJSON(w, http.StatusOK, resp)
					return

				case r.Method == http.MethodPost && action == "cancel":
					if ord.Status != "PENDING" {
						mu.Unlock()
						writeJSON(w, http.StatusConflict, ErrorResponse{Error: "invalid order state"})
						return
					}
					if time.Now().UTC().After(ord.ExpiresAt) {
						ord.Status = "EXPIRED"
						mu.Unlock()
						writeJSON(w, http.StatusGone, ErrorResponse{Error: "order payment session expired"})
						return
					}
					ord.Status = "CANCELLED"
					mu.Unlock()
					writeJSON(w, http.StatusOK, map[string]string{"order_id": ord.ID, "status": "CANCELLED"})
					return

				case r.Method == http.MethodPost && action == "pay":
					var req SimulatePayRequest
					_ = json.NewDecoder(r.Body).Decode(&req)
					if ord.Status == "EXPIRED" || (ord.Status == "PENDING" && time.Now().UTC().After(ord.ExpiresAt)) {
						ord.Status = "EXPIRED"
						mu.Unlock()
						writeJSON(w, http.StatusGone, ErrorResponse{Error: "order payment session expired"})
						return
					}
					if ord.Status == "CANCELLED" {
						mu.Unlock()
						writeJSON(w, http.StatusConflict, ErrorResponse{Error: "invalid order state"})
						return
					}
					if ord.Status == "PENDING" {
						now := time.Now().UTC()
						ord.Status = "PAID"
						ord.PaidAt = &now
						ord.ExitQR = makeExitToken(ord.ID, now)
						c := carts[ord.CartID]
						for barcode, qty := range c.Items {
							products[barcode].Stock -= qty
						}
					}
					resp := OrderStatusResponse{
						OrderID: ord.ID,
						Status:  ord.Status,
						Receipt: &ReceiptInfo{ExitQRPayload: ord.ExitQR},
					}
					mu.Unlock()
					writeJSON(w, http.StatusOK, resp)
					return
				}
				mu.Unlock()
			}
		}

		// POST /webhooks/payment
		if r.Method == http.MethodPost && path == "/webhooks/payment" {
			sig := r.Header.Get("X-Signature")
			if sig == "" {
				writeJSON(w, http.StatusUnauthorized, ErrorResponse{Error: "Missing X-Signature header"})
				return
			}
			rawBody, err := io.ReadAll(r.Body)
			if err != nil {
				writeJSON(w, http.StatusBadRequest, ErrorResponse{Error: "failed to read body"})
				return
			}

			secret := ""
			for _, k := range []string{"WEBHOOK_HMAC_SECRET", "HMAC_SECRET"} {
				if v := os.Getenv(k); v != "" {
					secret = v
					break
				}
			}
			gotMAC, err := hex.DecodeString(sig)
			mac := hmac.New(sha256.New, []byte(secret))
			mac.Write(rawBody)
			if err != nil || !hmac.Equal(gotMAC, mac.Sum(nil)) {
				writeJSON(w, http.StatusUnauthorized, ErrorResponse{Error: "invalid webhook HMAC signature"})
				return
			}

			var req WebhookPaymentRequest
			if err := json.Unmarshal(rawBody, &req); err != nil {
				writeJSON(w, http.StatusBadRequest, ErrorResponse{Error: "invalid json"})
				return
			}
			if req.OrderID == "" || req.TransactionID == "" || req.Amount < 0 {
				writeJSON(w, http.StatusBadRequest, ErrorResponse{Error: "order_id, transaction_id and non-negative amount are required"})
				return
			}

			mu.Lock()
			ord, ok := orders[req.OrderID]
			if !ok {
				mu.Unlock()
				writeJSON(w, http.StatusNotFound, ErrorResponse{Error: "order not found"})
				return
			}
			if ord.Status == "PAID" {
				exitQR := ord.ExitQR
				mu.Unlock()
				writeJSON(w, http.StatusOK, map[string]string{
					"order_id":        ord.ID,
					"status":          "PAID",
					"exit_qr_payload": exitQR,
				})
				return
			}
			if ord.Status == "CANCELLED" {
				mu.Unlock()
				writeJSON(w, http.StatusConflict, ErrorResponse{Error: "invalid order state"})
				return
			}
			if ord.Status == "EXPIRED" || time.Now().UTC().After(ord.ExpiresAt) {
				ord.Status = "EXPIRED"
				mu.Unlock()
				writeJSON(w, http.StatusGone, ErrorResponse{Error: "order payment session expired"})
				return
			}
			if ord.TotalAmount != req.Amount {
				mu.Unlock()
				writeJSON(w, http.StatusBadRequest, ErrorResponse{Error: "transaction amount does not match order total"})
				return
			}
			if processedTxns[req.TransactionID] {
				exitQR := ord.ExitQR
				mu.Unlock()
				writeJSON(w, http.StatusOK, map[string]string{
					"order_id":        ord.ID,
					"status":          "PAID",
					"exit_qr_payload": exitQR,
				})
				return
			}

			now := time.Now().UTC()
			ord.Status = "PAID"
			ord.PaidAt = &now
			ord.ExitQR = makeExitToken(ord.ID, now)
			processedTxns[req.TransactionID] = true
			c := carts[ord.CartID]
			for barcode, qty := range c.Items {
				products[barcode].Stock -= qty
			}
			exitQR := ord.ExitQR
			mu.Unlock()

			writeJSON(w, http.StatusOK, map[string]string{
				"order_id":        ord.ID,
				"status":          "PAID",
				"exit_qr_payload": exitQR,
			})
			return
		}

		writeJSON(w, http.StatusNotFound, ErrorResponse{Error: "endpoint not found"})
	})

	return httptest.NewServer(handler)
}
