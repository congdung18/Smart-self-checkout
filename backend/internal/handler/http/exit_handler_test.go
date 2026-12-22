package http_test

import (
	"fmt"
	"net/http"
	"testing"

	handler "smart-self-checkout/internal/handler/http"
	"smart-self-checkout/internal/service"
)

func TestExitQRValidation(t *testing.T) {
	svc := service.NewExitService(nil, nil, service.ExitServiceConfig{})
	router := handler.NewRouter(nil, nil, nil, handler.WithExitSimulator(handler.NewExitHandler(svc)))
	// A valid UUID prevents key validation from masking an incorrect QR response.
	const key = "00000000-0000-4000-8000-000000000001"
	for _, endpoint := range []struct{ path, body string }{
		{"preview", `{"exit_qr_payload":%q}`},
		{"verify", `{"action":"start","exit_qr_payload":%q}`},
	} {
		for _, tc := range []struct {
			name, qr string
			status   int
			code     string
		}{
			{"empty", "", 400, "INVALID_REQUEST"},
			{"spaces", "   ", 400, "INVALID_REQUEST"},
			{"mixed_whitespace", "\t\r\n\u00a0", 400, "INVALID_REQUEST"},
			{"malformed", "invalid", 422, "INVALID_EXIT_QR"},
		} {
			t.Run(endpoint.path+"/"+tc.name, func(t *testing.T) {
				body := fmt.Sprintf(endpoint.body, tc.qr)
				rec := doHTTPReq(router, http.MethodPost, "/api/v1/exit-simulator/"+endpoint.path, body, "Idempotency-Key", key)
				if rec.Code != tc.status || decodeJSONMap(t, rec)["error"] != tc.code {
					t.Fatalf("want %d %s, got %d %s", tc.status, tc.code, rec.Code, rec.Body)
				}
			})
		}
	}
}

func TestExitRoutesDefaultOff(t *testing.T) {
	router := handler.NewRouter(nil, nil, nil)
	if rec := doHTTPReq(router, http.MethodHead, "/api/v1/exit-simulator/products", ""); rec.Code != http.StatusNotFound {
		t.Errorf("disabled simulator exposed its clock: %d", rec.Code)
	}
	if rec := doHTTPReq(router, http.MethodHead, "/api/v1/exit-simulator/verify", ""); rec.Code != http.StatusNotFound {
		t.Errorf("disabled simulator exposed rescan status: %d", rec.Code)
	}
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
