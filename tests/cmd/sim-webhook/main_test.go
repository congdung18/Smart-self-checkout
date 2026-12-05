package main

import (
	"bytes"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/require"
)

func randomRuntimeSecret(t *testing.T) string {
	t.Helper()
	buf := make([]byte, 32)
	_, err := rand.Read(buf)
	require.NoError(t, err)
	return hex.EncodeToString(buf)
}

func TestSimWebhookCLI_WebhookMode(t *testing.T) {
	secret := randomRuntimeSecret(t)
	var gotSig string
	var gotReq webhookRequest

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		require.Equal(t, http.MethodPost, r.Method)
		require.Equal(t, "/api/v1/webhooks/payment", r.URL.Path)

		raw, err := io.ReadAll(r.Body)
		require.NoError(t, err)

		gotSig = r.Header.Get("X-Signature")
		mac := hmac.New(sha256.New, []byte(secret))
		mac.Write(raw)
		wantSig := hex.EncodeToString(mac.Sum(nil))
		require.Equal(t, wantSig, gotSig)

		require.NoError(t, json.Unmarshal(raw, &gotReq))
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"status":"PAID","exit_qr_payload":"EXIT|ORD-1|2026-12-02T03:00:00Z|0123456789abcdef"}`))
	}))
	defer srv.Close()

	env := func(k string) string {
		switch k {
		case "EXPO_PUBLIC_API_URL":
			return srv.URL + "/api/v1"
		case "WEBHOOK_HMAC_SECRET":
			return secret
		default:
			return ""
		}
	}

	var out bytes.Buffer
	err := run([]string{"--order", "ORD-1", "--amount", "25000", "--mode", "webhook"}, env, &out)
	require.NoError(t, err)
	require.Equal(t, "ORD-1", gotReq.OrderID)
	require.Equal(t, 25000, gotReq.Amount)
	require.NotEmpty(t, gotReq.TransactionID)
	require.Contains(t, out.String(), "HTTP 200")
}

func TestSimWebhookCLI_BypassMode(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		require.Equal(t, http.MethodPost, r.Method)
		require.Equal(t, "/api/v1/orders/ORD-2/pay", r.URL.Path)

		var req bypassRequest
		require.NoError(t, json.NewDecoder(r.Body).Decode(&req))
		require.Equal(t, "SIMULATED", req.Provider)

		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"order_id":"ORD-2","status":"PAID"}`))
	}))
	defer srv.Close()

	var out bytes.Buffer
	err := run([]string{"--api", srv.URL + "/api/v1", "--order", "ORD-2", "--mode", "bypass"}, func(string) string { return "" }, &out)
	require.NoError(t, err)
	require.Contains(t, out.String(), "HTTP 200")
}

func TestSimWebhookCLI_ValidationErrors(t *testing.T) {
	emptyEnv := func(string) string { return "" }
	var out bytes.Buffer

	err := run([]string{"--order", "ORD-1"}, emptyEnv, &out)
	require.ErrorContains(t, err, "--api")

	err = run([]string{"--api", "https://example.invalid/api/v1", "--order", "ORD-1", "--amount", "10000", "--mode", "webhook"}, emptyEnv, &out)
	require.ErrorContains(t, err, "WEBHOOK_HMAC_SECRET")

	envWithSecret := func(k string) string {
		if k == "HMAC_SECRET" {
			return randomRuntimeSecret(t)
		}
		return ""
	}
	err = run([]string{"--api", "https://example.invalid/api/v1", "--order", "ORD-1", "--mode", "webhook"}, envWithSecret, &out)
	require.ErrorContains(t, err, "--amount")
}
