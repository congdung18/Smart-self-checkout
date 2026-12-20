package vietqr_test

import (
	"strings"
	"testing"

	"smart-self-checkout/internal/adapter/vietqr"
)

func TestGeneratorPaymentIdentifiers(t *testing.T) {
	for _, tc := range []struct {
		bank, account string
		valid         bool
	}{
		{"970436", "000123", true},
		{"ICB", "A123", true},
		{"Vietinbank", strings.Repeat("1", 19), true},
		{"97043", "123", false},
		{"9704360", "123", false},
		{"VCB/abc", "123", false},
		{"VC B", "123", false},
		{"970436", "12 34", false},
		{"970436", "123&amount=1", false},
		{"970436", "123-45", false},
		{"970436", strings.Repeat("1", 20), false},
	} {
		g := vietqr.NewGenerator(tc.bank, tc.account, "")
		err := g.Validate()
		info, genErr := g.Generate("ORD-1", 100)
		if (err == nil) != tc.valid || (genErr == nil) != tc.valid || (info != nil) != tc.valid {
			t.Errorf("bank=%q account=%q: Validate=%v Generate=%v", tc.bank, tc.account, err, genErr)
		}
	}
}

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

	// Special characters & Vietnamese diacritics in accountName must be URL-escaped
	genSpecial := vietqr.NewGenerator("970436", "1234567890", "CỬA HÀNG A&B+C")
	infoSpecial, err := genSpecial.Generate("ORD-005", 0)
	if err != nil {
		t.Fatalf("Generate with special chars and 0 amount failed: %v", err)
	}
	if strings.Contains(infoSpecial.QRURL, "A&B+C") || !strings.Contains(infoSpecial.QRURL, "amount=0") {
		t.Errorf("expected URL-escaped accountName and amount=0, got %s", infoSpecial.QRURL)
	}
}
