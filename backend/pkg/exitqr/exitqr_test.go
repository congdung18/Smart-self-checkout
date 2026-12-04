package exitqr_test

import (
	"strings"
	"testing"
	"time"

	"smart-self-checkout/pkg/exitqr"
)

func TestGenerateExitToken(t *testing.T) {
	orderID := "ORD-20261128-abc12345"
	paidAt := time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC)
	secret := "test-secret-key-32-chars-minimum"

	token := exitqr.GenerateExitToken(orderID, paidAt, secret)
	if token == "" {
		t.Fatalf("expected non-empty exit token")
	}

	parts := strings.Split(token, "|")
	if len(parts) != 4 {
		t.Fatalf("expected 4 parts (EXIT|orderID|timestamp|signature), got %d: %s", len(parts), token)
	}

	if parts[0] != "EXIT" {
		t.Errorf("expected prefix EXIT, got %s", parts[0])
	}
	if parts[1] != orderID {
		t.Errorf("expected orderID %s, got %s", orderID, parts[1])
	}
	if len(parts[3]) != 16 {
		t.Errorf("expected 16-character signature prefix, got length %d", len(parts[3]))
	}

	// Non-UTC timezone representing the same instant must produce identical token
	vnZone := time.FixedZone("ICT", 7*3600)
	tokenLocal := exitqr.GenerateExitToken(orderID, paidAt.In(vnZone), secret)
	if tokenLocal != token {
		t.Errorf("expected identical token regardless of timezone, got %s vs %s", tokenLocal, token)
	}
}
