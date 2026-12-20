package tests_test

import (
	"bytes"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

type stubOptions struct {
	EnableExitSimulator bool
	EnableDemoPayment   bool
	ExitQRTTL           time.Duration
	ExitScanMax         time.Duration
	StoreID             string
}

type stubOrderItem struct {
	Barcode     string
	ProductName string
	UnitPrice   int
	Quantity    int
	Subtotal    int
}

type stubScanTokenClaims struct {
	OrderID        string    `json:"order_id"`
	StoreID        string    `json:"store_id"`
	IdempotencyKey string    `json:"idempotency_key"`
	StartedAt      time.Time `json:"started_at"`
	FinishBy       time.Time `json:"finish_by"`
}

type stubExitAttemptRecord struct {
	OrderID  string
	Barcodes []string
	Response ExitVerifyFinishResponse
}

var uuidV4Regex = regexp.MustCompile(`^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-4[0-9a-fA-F]{3}-[89abAB][0-9a-fA-F]{3}-[0-9a-fA-F]{12}$`)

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
	Items       []stubOrderItem
}

func defaultStubOptions() stubOptions {
	ttl := 30 * time.Minute
	if raw := strings.TrimSpace(os.Getenv("EXIT_QR_TTL_MINUTES")); raw != "" {
		if mins, err := strconv.Atoi(raw); err == nil && mins > 0 {
			ttl = time.Duration(mins) * time.Minute
		}
	}
	scanMax := 120 * time.Second
	if raw := strings.TrimSpace(os.Getenv("EXIT_SCAN_MAX_SECONDS")); raw != "" {
		if secs, err := strconv.Atoi(raw); err == nil && secs > 0 {
			scanMax = time.Duration(secs) * time.Second
		}
	}
	return stubOptions{
		EnableExitSimulator: true,
		EnableDemoPayment:   true,
		ExitQRTTL:           ttl,
		ExitScanMax:         scanMax,
		StoreID:             configuredStoreID(),
	}
}

// newContractStubServer creates a thread-safe in-memory HTTP server strictly mounted under /api/v1
// for running [Contract] tests before backend/ is merged.
func newContractStubServer(t *testing.T) *httptest.Server {
	t.Helper()
	return newContractStubServerWithOpts(t, defaultStubOptions())
}

func newContractStubServerWithOpts(t *testing.T, opts stubOptions) *httptest.Server {
	t.Helper()

	if opts.StoreID == "" {
		opts.StoreID = configuredStoreID()
	}
	if opts.ExitQRTTL <= 0 {
		opts.ExitQRTTL = 30 * time.Minute
	}
	if opts.ExitScanMax <= 0 {
		opts.ExitScanMax = 120 * time.Second
	}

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
	exitAttemptsByKey := make(map[string]*stubExitAttemptRecord)
	exitMatchedAt := make(map[string]time.Time)

	stubUUID := func() string {
		var b [16]byte
		_, _ = rand.Read(b[:])
		b[6] = (b[6] & 0x0f) | 0x40
		b[8] = (b[8] & 0x3f) | 0x80
		return fmt.Sprintf("%08x-%04x-%04x-%04x-%012x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16])
	}

	getExitSecret := func() string {
		for _, k := range []string{"EXIT_QR_SIGNING_SECRET", "WEBHOOK_HMAC_SECRET", "HMAC_SECRET"} {
			if v := os.Getenv(k); v != "" {
				return v
			}
		}
		return ""
	}

	signScanToken := func(claims stubScanTokenClaims) string {
		payloadBytes, _ := json.Marshal(claims)
		encoded := base64.RawURLEncoding.EncodeToString(payloadBytes)
		mac := hmac.New(sha256.New, []byte(getExitSecret()))
		mac.Write([]byte("SCAN|" + encoded))
		sig := hex.EncodeToString(mac.Sum(nil))
		return encoded + "." + sig
	}

	verifyScanToken := func(tok string) (*stubScanTokenClaims, bool) {
		dot := strings.IndexByte(tok, '.')
		if dot <= 0 || dot == len(tok)-1 {
			return nil, false
		}
		encoded, gotSigHex := tok[:dot], tok[dot+1:]
		gotSig, err := hex.DecodeString(gotSigHex)
		if err != nil {
			return nil, false
		}
		mac := hmac.New(sha256.New, []byte(getExitSecret()))
		mac.Write([]byte("SCAN|" + encoded))
		if !hmac.Equal(gotSig, mac.Sum(nil)) {
			return nil, false
		}
		rawClaims, err := base64.RawURLEncoding.DecodeString(encoded)
		if err != nil {
			return nil, false
		}
		var claims stubScanTokenClaims
		if err := json.Unmarshal(rawClaims, &claims); err != nil {
			return nil, false
		}
		return &claims, true
	}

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
		secret := getExitSecret()
		ts := paidAt.UTC().Format(time.RFC3339)
		unsigned := "EXIT|" + orderID + "|" + ts
		mac := hmac.New(sha256.New, []byte(secret))
		mac.Write([]byte(unsigned))
		sig := hex.EncodeToString(mac.Sum(nil))[:16]
		return unsigned + "|" + sig
	}

	writeExitErr := func(w http.ResponseWriter, code int, errCode string, confirmedAt *time.Time) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(code)
		_ = json.NewEncoder(w).Encode(ExitErrorResponse{
			Error:       errCode,
			ConfirmedAt: confirmedAt,
		})
	}

	decodeSingleJSON := func(r io.Reader, dst any) error {
		dec := json.NewDecoder(r)
		if err := dec.Decode(dst); err != nil {
			return err
		}
		if err := dec.Decode(&struct{}{}); err != io.EOF {
			return fmt.Errorf("unexpected trailing JSON token")
		}
		return nil
	}

	looksLikeExitQRPayload := func(s string) bool {
		parts := strings.Split(s, "|")
		if len(parts) != 4 || parts[0] != "EXIT" || parts[1] == "" || !sig16HexPattern.MatchString(parts[3]) {
			return false
		}
		_, err := time.Parse(time.RFC3339, parts[2])
		return err == nil
	}

	validateExitQRInLock := func(rawPayload string) (*stubOrder, time.Time, int, string, *time.Time) {
		parts := strings.Split(rawPayload, "|")
		if len(parts) != 4 || parts[0] != "EXIT" || parts[1] == "" || !sig16HexPattern.MatchString(parts[3]) {
			return nil, time.Time{}, http.StatusUnprocessableEntity, "INVALID_EXIT_QR", nil
		}
		paidAt, err := time.Parse(time.RFC3339, parts[2])
		if err != nil || paidAt.Location() != time.UTC {
			return nil, time.Time{}, http.StatusUnprocessableEntity, "INVALID_EXIT_QR", nil
		}
		mac := hmac.New(sha256.New, []byte(getExitSecret()))
		mac.Write([]byte("EXIT|" + parts[1] + "|" + parts[2]))
		wantSig := hex.EncodeToString(mac.Sum(nil))[:16]
		if !hmac.Equal([]byte(parts[3]), []byte(wantSig)) {
			return nil, time.Time{}, http.StatusUnprocessableEntity, "INVALID_EXIT_QR", nil
		}
		ord, ok := orders[parts[1]]
		if !ok {
			return nil, time.Time{}, http.StatusUnprocessableEntity, "INVALID_EXIT_QR", nil
		}
		if ord.Status != "PAID" || ord.PaidAt == nil {
			return nil, time.Time{}, http.StatusUnprocessableEntity, "ORDER_NOT_PAID", nil
		}
		if !paidAt.UTC().Truncate(time.Second).Equal(ord.PaidAt.UTC().Truncate(time.Second)) {
			return nil, time.Time{}, http.StatusUnprocessableEntity, "INVALID_EXIT_QR", nil
		}
		c := carts[ord.CartID]
		if c == nil || c.StoreID != opts.StoreID {
			return nil, time.Time{}, http.StatusForbidden, "STORE_MISMATCH", nil
		}
		if confirmedAt, confirmed := exitMatchedAt[ord.ID]; confirmed {
			ts := confirmedAt
			return nil, time.Time{}, http.StatusConflict, "EXIT_ALREADY_CONFIRMED", &ts
		}
		exitExpiresAt := ord.PaidAt.UTC().Add(opts.ExitQRTTL)
		if !time.Now().UTC().Before(exitExpiresAt) {
			return nil, time.Time{}, http.StatusGone, "EXIT_QR_EXPIRED", nil
		}
		return ord, exitExpiresAt, 0, "", nil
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
				if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
					writeJSON(w, http.StatusBadRequest, ErrorResponse{Error: "invalid request body"})
					return
				}
				bc := strings.TrimSpace(req.Barcode)
				if bc == "" {
					writeJSON(w, http.StatusBadRequest, ErrorResponse{Error: "invalid request body"})
					return
				}
				if looksLikeExitQRPayload(bc) {
					writeJSON(w, http.StatusBadRequest, ErrorResponse{Error: "barcode format reserved for exit QR"})
					return
				}
				if req.Quantity <= 0 {
					req.Quantity = 1
				}
				mu.Lock()
				p, exists := products[bc]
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
				c.Items[bc] += req.Quantity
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
					var req struct {
						Quantity *int `json:"quantity"`
					}
					if err := decodeSingleJSON(r.Body, &req); err != nil || req.Quantity == nil {
						mu.Unlock()
						writeJSON(w, http.StatusBadRequest, ErrorResponse{Error: "quantity is required"})
						return
					}
					if *req.Quantity > 0 && looksLikeExitQRPayload(strings.TrimSpace(barcode)) {
						mu.Unlock()
						writeJSON(w, http.StatusBadRequest, ErrorResponse{Error: "barcode format reserved for exit QR"})
						return
					}
					if *req.Quantity <= 0 {
						delete(c.Items, barcode)
					} else {
						if _, exists := c.Items[barcode]; !exists {
							mu.Unlock()
							writeJSON(w, http.StatusNotFound, ErrorResponse{Error: "item not in cart"})
							return
						}
						c.Items[barcode] = *req.Quantity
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
			for bc := range c.Items {
				if looksLikeExitQRPayload(bc) {
					mu.Unlock()
					writeJSON(w, http.StatusBadRequest, ErrorResponse{Error: "barcode format reserved for exit QR"})
					return
				}
			}

			summary := buildCartSummary(c)
			if int64(summary.TotalAmount) > math.MaxInt32 {
				mu.Unlock()
				writeJSON(w, http.StatusBadRequest, ErrorResponse{Error: "cart total exceeds maximum order amount"})
				return
			}
			seq++
			now := time.Now().UTC()
			frozenItems := make([]stubOrderItem, 0, len(summary.Items))
			for _, it := range summary.Items {
				frozenItems = append(frozenItems, stubOrderItem{
					Barcode:     it.Barcode,
					ProductName: it.Name,
					UnitPrice:   it.UnitPrice,
					Quantity:    it.Quantity,
					Subtotal:    it.Subtotal,
				})
			}
			ord := &stubOrder{
				ID:          fmt.Sprintf("ORD-stub-%04d", seq),
				CartID:      c.ID,
				TotalAmount: summary.TotalAmount,
				Status:      "PENDING",
				CreatedAt:   now,
				ExpiresAt:   now.Add(5 * time.Minute),
				Items:       frozenItems,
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
					if !opts.EnableDemoPayment {
						mu.Unlock()
						writeJSON(w, http.StatusNotFound, ErrorResponse{Error: "endpoint not found"})
						return
					}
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

		// Phase 2 Exit Simulator routes
		if strings.HasPrefix(path, "/exit-simulator") {
			if !opts.EnableExitSimulator {
				writeJSON(w, http.StatusNotFound, ErrorResponse{Error: "endpoint not found"})
				return
			}

			// GET /exit-simulator/products
			if r.Method == http.MethodGet && path == "/exit-simulator/products" {
				mu.Lock()
				items := make([]ExitProductItem, 0, len(products))
				for _, p := range products {
					if p.IsActive && !looksLikeExitQRPayload(p.Barcode) {
						items = append(items, ExitProductItem{
							Barcode: p.Barcode,
							Name:    p.Name,
						})
					}
				}
				mu.Unlock()
				sort.Slice(items, func(i, j int) bool {
					return items[i].Barcode < items[j].Barcode
				})
				writeJSON(w, http.StatusOK, ExitProductsResponse{Items: items})
				return
			}

			// POST /exit-simulator/preview
			if r.Method == http.MethodPost && path == "/exit-simulator/preview" {
				var req ExitPreviewRequest
				if err := decodeSingleJSON(r.Body, &req); err != nil || strings.TrimSpace(req.ExitQRPayload) == "" {
					writeExitErr(w, http.StatusBadRequest, "INVALID_REQUEST", nil)
					return
				}
				mu.Lock()
				ord, exitExpiresAt, errHTTP, errCode, confirmedAt := validateExitQRInLock(strings.TrimSpace(req.ExitQRPayload))
				mu.Unlock()
				if errCode != "" {
					writeExitErr(w, errHTTP, errCode, confirmedAt)
					return
				}
				writeJSON(w, http.StatusOK, ExitPreviewResponse{
					OrderID:       ord.ID,
					ExitExpiresAt: exitExpiresAt,
				})
				return
			}

			// POST /exit-simulator/verify
			if r.Method == http.MethodPost && path == "/exit-simulator/verify" {
				keys := r.Header.Values("Idempotency-Key")
				if len(keys) != 1 || !uuidV4Regex.MatchString(strings.TrimSpace(keys[0])) {
					writeExitErr(w, http.StatusBadRequest, "INVALID_REQUEST", nil)
					return
				}
				idempKey := strings.ToLower(strings.TrimSpace(keys[0]))

				rawBody, err := io.ReadAll(r.Body)
				if err != nil {
					writeExitErr(w, http.StatusBadRequest, "INVALID_REQUEST", nil)
					return
				}
				var envelope struct {
					Action string `json:"action"`
				}
				if err := decodeSingleJSON(bytes.NewReader(rawBody), &envelope); err != nil {
					writeExitErr(w, http.StatusBadRequest, "INVALID_REQUEST", nil)
					return
				}

				switch envelope.Action {
				case "start":
					var req ExitVerifyStartRequest
					if err := json.Unmarshal(rawBody, &req); err != nil || strings.TrimSpace(req.ExitQRPayload) == "" {
						writeExitErr(w, http.StatusBadRequest, "INVALID_REQUEST", nil)
						return
					}
					mu.Lock()
					ord, _, errHTTP, errCode, confirmedAt := validateExitQRInLock(strings.TrimSpace(req.ExitQRPayload))
					if errCode != "" {
						mu.Unlock()
						writeExitErr(w, errHTTP, errCode, confirmedAt)
						return
					}
					now := time.Now().UTC()
					finishBy := now.Add(opts.ExitScanMax)
					scanToken := signScanToken(stubScanTokenClaims{
						OrderID:        ord.ID,
						StoreID:        opts.StoreID,
						IdempotencyKey: idempKey,
						StartedAt:      now,
						FinishBy:       finishBy,
					})
					mu.Unlock()
					writeJSON(w, http.StatusOK, ExitVerifyStartResponse{
						ScanToken: scanToken,
						FinishBy:  finishBy,
					})
					return

				case "finish":
					var req ExitVerifyFinishRequest
					if err := json.Unmarshal(rawBody, &req); err != nil || strings.TrimSpace(req.ScanToken) == "" || len(req.ScannedBarcodes) == 0 {
						writeExitErr(w, http.StatusBadRequest, "INVALID_REQUEST", nil)
						return
					}
					claims, ok := verifyScanToken(strings.TrimSpace(req.ScanToken))
					if !ok || claims.OrderID == "" || strings.ToLower(claims.IdempotencyKey) != idempKey {
						writeExitErr(w, http.StatusBadRequest, "INVALID_REQUEST", nil)
						return
					}
					if claims.StoreID != opts.StoreID {
						writeExitErr(w, http.StatusForbidden, "STORE_MISMATCH", nil)
						return
					}

					trimmedBarcodes := make([]string, 0, len(req.ScannedBarcodes))
					for _, rawBC := range req.ScannedBarcodes {
						bc := strings.TrimSpace(rawBC)
						if len(bc) == 0 || len(bc) > 64 || looksLikeExitQRPayload(bc) {
							writeExitErr(w, http.StatusBadRequest, "INVALID_REQUEST", nil)
							return
						}
						trimmedBarcodes = append(trimmedBarcodes, bc)
					}

					mu.Lock()
					ord, ok := orders[claims.OrderID]
					if !ok {
						mu.Unlock()
						writeExitErr(w, http.StatusUnprocessableEntity, "INVALID_EXIT_QR", nil)
						return
					}
					if ord.Status != "PAID" || ord.PaidAt == nil {
						mu.Unlock()
						writeExitErr(w, http.StatusUnprocessableEntity, "ORDER_NOT_PAID", nil)
						return
					}

					// 1. Resolve Idempotency-Key BEFORE prior-exit or deadline checks.
					if prev, exists := exitAttemptsByKey[idempKey]; exists {
						sameOrder := prev.OrderID == ord.ID
						sameBarcodes := len(prev.Barcodes) == len(trimmedBarcodes)
						if sameBarcodes {
							for i := range prev.Barcodes {
								if prev.Barcodes[i] != trimmedBarcodes[i] {
									sameBarcodes = false
									break
								}
							}
						}
						mu.Unlock()
						if !sameOrder || !sameBarcodes {
							writeExitErr(w, http.StatusConflict, "IDEMPOTENCY_CONFLICT", nil)
							return
						}
						writeJSON(w, http.StatusOK, prev.Response)
						return
					}

					// 2. Reject prior MATCH.
					if confirmedAt, confirmed := exitMatchedAt[ord.ID]; confirmed {
						ts := confirmedAt
						mu.Unlock()
						writeExitErr(w, http.StatusConflict, "EXIT_ALREADY_CONFIRMED", &ts)
						return
					}

					// 3. Reject scan deadline exceeded.
					now := time.Now().UTC()
					if !now.Before(claims.FinishBy) {
						mu.Unlock()
						writeExitErr(w, http.StatusGone, "SCAN_DEADLINE_EXCEEDED", nil)
						return
					}

					// 4. Compute union comparison.
					expectedCounts := make(map[string]int, len(ord.Items))
					snapshotNames := make(map[string]string, len(ord.Items))
					unionSet := make(map[string]struct{})
					for _, it := range ord.Items {
						expectedCounts[it.Barcode] += it.Quantity
						snapshotNames[it.Barcode] = it.ProductName
						unionSet[it.Barcode] = struct{}{}
					}
					scannedCounts := make(map[string]int, len(trimmedBarcodes))
					for _, bc := range trimmedBarcodes {
						scannedCounts[bc]++
						unionSet[bc] = struct{}{}
					}
					allBarcodes := make([]string, 0, len(unionSet))
					for bc := range unionSet {
						allBarcodes = append(allBarcodes, bc)
					}
					sort.Strings(allBarcodes)

					rows := make([]ExitComparisonRow, 0, len(allBarcodes))
					overallResult := "MATCH"
					for _, bc := range allBarcodes {
						exp := expectedCounts[bc]
						scn := scannedCounts[bc]
						delta := scn - exp
						var rowStatus string
						switch {
						case delta == 0:
							rowStatus = "MATCH"
						case delta < 0:
							rowStatus = "MISSING"
							overallResult = "MISMATCH"
						case exp == 0:
							rowStatus = "UNEXPECTED"
							overallResult = "MISMATCH"
						default:
							rowStatus = "EXCESS"
							overallResult = "MISMATCH"
						}

						var namePtr *string
						if snapName, ok := snapshotNames[bc]; ok && snapName != "" {
							n := snapName
							namePtr = &n
						} else if prod, ok := products[bc]; ok && prod.Name != "" {
							n := prod.Name
							namePtr = &n
						}

						rows = append(rows, ExitComparisonRow{
							Barcode:     bc,
							ProductName: namePtr,
							Expected:    exp,
							Scanned:     scn,
							Delta:       delta,
							Status:      rowStatus,
						})
					}

					resp := ExitVerifyFinishResponse{
						AttemptID:  stubUUID(),
						OrderID:    ord.ID,
						CheckedAt:  now,
						Result:     overallResult,
						Comparison: rows,
					}
					savedBarcodes := append([]string(nil), trimmedBarcodes...)
					exitAttemptsByKey[idempKey] = &stubExitAttemptRecord{
						OrderID:  ord.ID,
						Barcodes: savedBarcodes,
						Response: resp,
					}
					if overallResult == "MATCH" {
						exitMatchedAt[ord.ID] = now
					}
					mu.Unlock()
					writeJSON(w, http.StatusCreated, resp)
					return

				default:
					writeExitErr(w, http.StatusBadRequest, "INVALID_REQUEST", nil)
					return
				}
			}
		}

		writeJSON(w, http.StatusNotFound, ErrorResponse{Error: "endpoint not found"})
	})

	return httptest.NewServer(handler)
}
