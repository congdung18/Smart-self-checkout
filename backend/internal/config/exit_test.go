package config_test

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"strconv"
	"strings"
	"testing"
	"time"

	"smart-self-checkout/internal/config"
	"smart-self-checkout/internal/domain"
)

func configureExitTest(t *testing.T) {
	t.Helper()
	t.Setenv("SKIP_DOTENV", "1")
	t.Setenv("ENV", "development")
	t.Setenv("STRICT_CONFIG", "")
	t.Setenv("ENABLE_EXIT_SIMULATOR", "true")
	t.Setenv("HMAC_SECRET", "")
	for _, key := range []string{"EXIT_QR_SIGNING_SECRET", "WEBHOOK_HMAC_SECRET"} {
		var secret [sha256.Size]byte
		if _, err := rand.Read(secret[:]); err != nil {
			t.Fatal(err)
		}
		t.Setenv(key, hex.EncodeToString(secret[:]))
	}
}

func TestExitConfig(t *testing.T) {
	configureExitTest(t)
	for _, key := range []string{"ENABLE_DEMO_PAYMENT", "ENABLE_EXIT_SIMULATOR", "EXIT_QR_TTL_MINUTES", "EXIT_SCAN_MAX_SECONDS", "EXIT_MAX_SCAN_ITEMS", "EXIT_TX_TIMEOUT_SECONDS"} {
		t.Setenv(key, "")
	}
	cfg := config.Load()
	if cfg.EnableDemoPayment || cfg.EnableExitSimulator || cfg.ExitQRTTL != 30*time.Minute || cfg.ExitScanMaxDuration <= 0 ||
		cfg.ExitMaxScanItems != 500 || cfg.ExitTxTimeout != 3*time.Second {
		t.Fatal("unexpected demo defaults")
	}
	t.Setenv("ENABLE_EXIT_SIMULATOR", "true")
	t.Setenv("EXIT_QR_TTL_MINUTES", "7")
	t.Setenv("EXIT_SCAN_MAX_SECONDS", "75")
	t.Setenv("EXIT_MAX_SCAN_ITEMS", "12")
	t.Setenv("EXIT_TX_TIMEOUT_SECONDS", "2")
	cfg = config.Load()
	if err := cfg.Validate(); err != nil {
		t.Fatal(err)
	}
	if !cfg.EnableExitSimulator || cfg.EnableDemoPayment || cfg.ExitQRTTL != 7*time.Minute || cfg.ExitScanMaxDuration != 75*time.Second ||
		cfg.ExitMaxScanItems != 12 || cfg.ExitTxTimeout != 2*time.Second {
		t.Fatal("unexpected overrides")
	}
	t.Setenv("ENABLE_DEMO_PAYMENT", "true")
	if !config.Load().EnableDemoPayment {
		t.Fatal("demo not enabled")
	}
	t.Setenv("ENV", "production")
	cfg = config.Load()
	if cfg.EnableDemoPayment || cfg.EnableExitSimulator {
		t.Fatal("production exposed development routes")
	}
	t.Setenv("ENV", "development")
	for _, key := range []string{"EXIT_QR_TTL_MINUTES", "EXIT_SCAN_MAX_SECONDS", "EXIT_MAX_SCAN_ITEMS", "EXIT_TX_TIMEOUT_SECONDS"} {
		t.Run(key, func(t *testing.T) {
			for _, value := range []string{"0", "-2", "bad", "9223372036854775807"} {
				t.Setenv(key, value)
				if config.Load().Validate() == nil {
					t.Errorf("accepted %s=%q", key, value)
				}
			}
		})
	}
}

func TestExitSigningSecrets(t *testing.T) {
	configureExitTest(t)
	cfg := config.Load()
	if err := cfg.Validate(); err != nil {
		t.Fatal(err)
	}
	reloaded := config.Load()
	if cfg.ExitQRSigningSecret != reloaded.ExitQRSigningSecret || cfg.WebhookHMACSecret != reloaded.WebhookHMACSecret {
		t.Fatal("signing secrets changed on reload")
	}
	for _, tc := range []struct{ name, key, value string }{
		{"missing_exit", "EXIT_QR_SIGNING_SECRET", " "},
		{"missing_webhook", "WEBHOOK_HMAC_SECRET", ""},
		{"shared", "EXIT_QR_SIGNING_SECRET", cfg.WebhookHMACSecret},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv(tc.key, tc.value)
			if config.Load().Validate() == nil {
				t.Fatal("accepted unsafe simulator signing configuration")
			}
		})
	}
	t.Setenv("WEBHOOK_HMAC_SECRET", "")
	t.Setenv("HMAC_SECRET", cfg.WebhookHMACSecret)
	if err := config.Load().Validate(); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HMAC_SECRET", cfg.ExitQRSigningSecret)
	if config.Load().Validate() == nil {
		t.Fatal("accepted shared legacy signing key")
	}
}

func TestExitPayloadBudget(t *testing.T) {
	configureExitTest(t)
	t.Setenv("EXIT_MAX_SCAN_ITEMS", strconv.Itoa(config.MaxExitScanItems))
	if err := config.Load().Validate(); err != nil {
		t.Fatal(err)
	}
	for _, n := range []int{config.MaxExitScanItems + 1, 60000} {
		t.Setenv("EXIT_MAX_SCAN_ITEMS", strconv.Itoa(n))
		if config.Load().Validate() == nil {
			t.Errorf("accepted %d items", n)
		}
	}
	t.Setenv("EXIT_MAX_SCAN_ITEMS", "")
	t.Setenv("STORE_ID", strings.Repeat("đ", domain.DefaultMaxStoreIDLen+1))
	if config.Load().Validate() != domain.ErrInvalidStoreID {
		t.Fatal("accepted invalid simulator store")
	}
}
