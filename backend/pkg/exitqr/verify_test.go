package exitqr_test

import (
	"crypto/rand"
	"crypto/sha256"
	"strings"
	"testing"
	"time"

	"smart-self-checkout/pkg/exitqr"
)

func TestVerifySignedTokens(t *testing.T) {
	key := make([]byte, sha256.Size)
	if _, err := rand.Read(key); err != nil {
		t.Fatal(err)
	}
	secret := string(key)
	now := time.Now().UTC()
	qr := exitqr.GenerateExitToken("order", now, secret)
	id, paid, err := exitqr.VerifyExitToken(qr, secret)
	if err != nil || id != "order" || !paid.Equal(now.Truncate(time.Second)) {
		t.Fatal("phase 1 QR rejected")
	}
	for _, bad := range []string{"", qr + "|x", strings.Replace(qr, "order", "other", 1), strings.Replace(qr, "Z", "+00:00", 1)} {
		if _, _, err := exitqr.VerifyExitToken(bad, secret); err == nil {
			t.Error("accepted malformed QR")
		}
	}
	c := exitqr.ScanClaims{OrderID: id, StoreID: "s", Key: t.Name(), StartedAt: now, FinishBy: now.Add(time.Minute)}
	token, err := exitqr.SignScanToken(c, secret)
	if err != nil {
		t.Fatal(err)
	}
	decoded, err := exitqr.VerifyScanToken(token, secret)
	if err != nil || decoded != c {
		t.Fatal("scan claims failed round trip")
	}
	for _, bad := range []string{qr, "", token + "x", "x" + token} {
		if _, err := exitqr.VerifyScanToken(bad, secret); err == nil {
			t.Error("accepted invalid scan token")
		}
	}
}
