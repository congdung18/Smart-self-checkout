package service

import (
	"slices"
	"strings"
	"testing"
	"unicode/utf8"

	"smart-self-checkout/internal/domain"
	"smart-self-checkout/pkg/exitqr"
)

func TestExitComparison(t *testing.T) {
	items := []domain.ComparisonRow{{Expected: 2, Scanned: 2}, {Expected: 2, Scanned: 1}, {Expected: 1, Scanned: 2}, {Scanned: 1}}
	if compareExitItems(items[:1]) != domain.ExitMatch || compareExitItems(items) != domain.ExitMismatch {
		t.Fatal("incorrect overall result")
	}
	for i, want := range []string{"MATCH", "MISSING", "EXCESS", "UNEXPECTED"} {
		if items[i].Status != want || items[i].Delta != items[i].Scanned-items[i].Expected {
			t.Errorf("row %d: %+v", i, items[i])
		}
	}
}

func TestNormalizeScans(t *testing.T) {
	for _, bad := range [][]string{nil, {" "}, {"valid", ""}, {"a\x00b"}, {strings.Repeat("đ", 65)}} {
		if _, err := normalizeScans(bad); err == nil {
			t.Errorf("accepted %q", bad)
		}
	}
	codes, err := normalizeScans([]string{" 001 ", "001", strings.Repeat("đ", 64)})
	if err != nil || len(codes) != 3 || codes[0] != "001" || codes[1] != "001" {
		t.Fatal("lost barcode or duplicate")
	}
	if _, err := normalizeScans([]string{"EXIT|SKU", "EXIT|A|B|C"}); err != nil {
		t.Fatal("ordinary barcodes with separators should be compared")
	}
}

func FuzzNormalizeExitScans(f *testing.F) {
	for _, seed := range []string{"", " 001 ", "\u00a0A\t", "a\x00b", "\xff", strings.Repeat("đ", 64), strings.Repeat("đ", 65)} {
		f.Add(seed)
	}
	f.Fuzz(func(t *testing.T, raw string) {
		batch := []string{raw, "001", raw}
		want := strings.TrimSpace(raw)
		got, err := normalizeScans(batch)
		if want == "" || !utf8.ValidString(want) || strings.ContainsRune(want, 0) ||
			len([]rune(want)) > domain.MaxBarcodeChars || exitqr.LooksLikeExitPayload(want) {
			if err != domain.ErrExitRequest || got != nil {
				t.Fatal("invalid barcode produced a partial batch")
			}
			return
		}
		if err != nil || !slices.Equal(got, []string{want, "001", want}) {
			t.Fatal("barcode identity, duplicates or order changed")
		}
		retry, err := normalizeScans(got)
		if err != nil || !slices.Equal(got, retry) {
			t.Fatal("normalization changed on retry")
		}
	})
}
