package exitqr

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"strings"
	"time"
)

var ErrInvalidToken = errors.New("invalid exit token")

func parseExitPayload(payload string) (string, time.Time, error) {
	parts := strings.SplitN(payload, "|", 5)
	if len(parts) != 4 || parts[0] != TokenPrefix || parts[1] == "" || len(parts[3]) != SignatureTruncLen {
		return "", time.Time{}, ErrInvalidToken
	}
	paid, err := time.Parse(time.RFC3339, parts[2])
	if err != nil {
		return "", time.Time{}, ErrInvalidToken
	}
	return parts[1], paid, nil
}

// LooksLikeExitPayload identifies receipts for exclusion from barcode storage.
// It does not authenticate them, including receipts signed by another store.
func LooksLikeExitPayload(payload string) bool {
	payload = strings.TrimSpace(payload)
	if !strings.HasPrefix(payload, TokenPrefix+"|") {
		return false
	}
	_, _, err := parseExitPayload(payload)
	return err == nil
}

// VerifyExitToken accepts only the canonical Phase 1 UTC timestamp and signature.
func VerifyExitToken(payload, secret string) (string, time.Time, error) {
	id, paid, err := parseExitPayload(payload)
	if secret == "" || err != nil || !hmac.Equal([]byte(payload), []byte(GenerateExitToken(id, paid, secret))) {
		return "", time.Time{}, ErrInvalidToken
	}
	return id, paid, nil
}

type ScanClaims struct {
	OrderID   string    `json:"order_id"`
	StoreID   string    `json:"store_id"`
	Key       string    `json:"idempotency_key"`
	StartedAt time.Time `json:"started_at"`
	FinishBy  time.Time `json:"finish_by"`
}

func scanMAC(body, secret string) []byte {
	mac := hmac.New(sha256.New, []byte(secret))
	// Separate the scan signature from the Phase 1 receipt signature.
	mac.Write([]byte("SSC-SCAN-v1." + body))
	return mac.Sum(nil)
}

func SignScanToken(claims ScanClaims, secret string) (string, error) {
	if secret == "" {
		return "", ErrInvalidToken
	}
	data, err := json.Marshal(claims)
	if err != nil {
		return "", err
	}
	body := base64.RawURLEncoding.EncodeToString(data)
	return body + "." + base64.RawURLEncoding.EncodeToString(scanMAC(body, secret)), nil
}

func VerifyScanToken(token, secret string) (ScanClaims, error) {
	var claims ScanClaims
	body, sig, ok := strings.Cut(token, ".")
	if !ok || secret == "" || !hmac.Equal([]byte(sig), []byte(base64.RawURLEncoding.EncodeToString(scanMAC(body, secret)))) {
		return claims, ErrInvalidToken
	}
	data, err := base64.RawURLEncoding.DecodeString(body)
	if err != nil || json.Unmarshal(data, &claims) != nil {
		return ScanClaims{}, ErrInvalidToken
	}
	if claims.OrderID == "" || claims.StoreID == "" || claims.Key == "" ||
		claims.StartedAt.IsZero() || !claims.FinishBy.After(claims.StartedAt) {
		return ScanClaims{}, ErrInvalidToken
	}
	return claims, nil
}
