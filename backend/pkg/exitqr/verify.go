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

// VerifyExitToken accepts only the canonical Phase 1 UTC timestamp and signature.
func VerifyExitToken(payload, secret string) (string, time.Time, error) {
	parts := strings.SplitN(payload, "|", 5)
	if secret == "" || len(parts) != 4 || parts[0] != TokenPrefix || parts[1] == "" || len(parts[3]) != SignatureTruncLen {
		return "", time.Time{}, ErrInvalidToken
	}
	paid, err := time.Parse(time.RFC3339, parts[2])
	if err != nil || !hmac.Equal([]byte(payload), []byte(GenerateExitToken(parts[1], paid, secret))) {
		return "", time.Time{}, ErrInvalidToken
	}
	return parts[1], paid, nil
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
