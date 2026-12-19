package http_test

import (
	"net/http"
	"testing"

	handler "smart-self-checkout/internal/handler/http"
)

func TestExitRoutesDefaultOff(t *testing.T) {
	router := handler.NewRouter(nil, nil, nil)
	for _, path := range []string{"/orders/demo/pay", "/exit-simulator/preview", "/exit-simulator/verify", "/exit-simulator/products"} {
		method := http.MethodPost
		if path == "/exit-simulator/products" {
			method = http.MethodGet
		}
		rec := doHTTPReq(router, method, "/api/v1"+path, "")
		if rec.Code != http.StatusNotFound {
			t.Errorf("%s: got %d", path, rec.Code)
		}
	}
}

func TestExitRequestValidation(t *testing.T) {
	router := handler.NewRouter(nil, nil, nil, handler.WithExitSimulator(handler.NewExitHandler(nil)))
	for _, tc := range []struct{ path, body string }{
		{"preview", `{}`},
		{"preview", `{"exit_qr_payload":" ","other":true}`},
		{"preview", `{} {}`},
		{"verify", `{"action":"other"}`},
		{"verify", `{"action":"start","scanned_barcodes":[]}`},
		{"verify", `{"action":"finish","scanned_barcodes":[]}`},
	} {
		rec := doHTTPReq(router, http.MethodPost, "/api/v1/exit-simulator/"+tc.path, tc.body, "Idempotency-Key", "bad")
		if rec.Code != 400 || rec.Body.String() != "{\"error\":\"INVALID_REQUEST\"}\n" {
			t.Errorf("%s: got %d %s", tc.path, rec.Code, rec.Body)
		}
	}
	if rec := doHTTPReq(router, http.MethodPost, "/api/v1/orders/demo/pay", ""); rec.Code != 404 {
		t.Error("scanner enabled demo payment")
	}
}
