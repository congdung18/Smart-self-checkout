package exitqr

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"time"
)

const (
	TokenPrefix       = "EXIT"
	SignatureTruncLen = 16
)

// GenerateExitToken tạo chuỗi Exit QR payload có chữ ký an toàn cho cổng an ninh
func GenerateExitToken(orderID string, paidAt time.Time, secret string) string {
	timestamp := paidAt.UTC().Format(time.RFC3339)
	data := fmt.Sprintf("%s|%s|%s", TokenPrefix, orderID, timestamp)

	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(data))
	signature := hex.EncodeToString(mac.Sum(nil))

	if len(signature) > SignatureTruncLen {
		signature = signature[:SignatureTruncLen]
	}

	return fmt.Sprintf("%s|%s", data, signature)
}
