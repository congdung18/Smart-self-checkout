package vietqr_test

import (
	"strings"
	"testing"

	"smart-self-checkout/internal/adapter/vietqr"
)

func TestGenerator_Generate(t *testing.T) {
	gen := vietqr.NewGenerator("970436", "1234567890", "TEST MERCHANT")

	info, err := gen.Generate("ORD-001", 50000)
	if err != nil {
		t.Fatalf("Generate failed: %v", err)
	}

	if !strings.Contains(info.QRURL, "970436-1234567890") {
		t.Errorf("QRURL missing bank/account: %s", info.QRURL)
	}
	if !strings.Contains(info.QRURL, "amount=50000") {
		t.Errorf("QRURL missing amount: %s", info.QRURL)
	}
	if !strings.Contains(info.DeepLink, "bank=970436") {
		t.Errorf("DeepLink missing bank: %s", info.DeepLink)
	}
}

func TestGenerator_CustomOptions(t *testing.T) {
	customTmpl := "https://custom.qr/%s/%s/%d/%s/%s"
	gen := vietqr.NewGenerator(
		"970436", "1234567890", "TEST",
		vietqr.WithImageTemplate(customTmpl),
	)

	info, err := gen.Generate("ORD-002", 20000)
	if err != nil {
		t.Fatalf("Generate failed: %v", err)
	}
	if !strings.HasPrefix(info.QRURL, "https://custom.qr/") {
		t.Errorf("expected custom prefix, got %s", info.QRURL)
	}

	genBase := vietqr.NewGenerator("970436", "1234567890", "TEST", vietqr.WithBaseURL("https://proxy.vietqr.local/img/"))
	infoBase, err := genBase.Generate("ORD-003", 15000)
	if err != nil {
		t.Fatalf("Generate with base URL failed: %v", err)
	}
	if !strings.HasPrefix(infoBase.QRURL, "https://proxy.vietqr.local/img/970436-1234567890") {
		t.Errorf("unexpected QRURL with base URL: %s", infoBase.QRURL)
	}

	genInvalid := vietqr.NewGenerator("", "", "TEST")
	if _, err := genInvalid.Generate("ORD-004", 10000); err == nil {
		t.Errorf("expected error when bank_id or account_no is missing")
	}
}
