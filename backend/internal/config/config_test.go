package config_test

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"smart-self-checkout/internal/config"
	"smart-self-checkout/internal/domain"
)

func TestConfig_Defaults(t *testing.T) {
	t.Setenv("ENABLE_EXIT_SIMULATOR", "")
	// Skip auto-loading .env from disk so we test clean defaults
	t.Setenv("SKIP_DOTENV", "1")
	t.Setenv("PORT", "")
	t.Setenv("ENV", "")
	t.Setenv("ORDER_TTL", "")
	t.Setenv("ORDER_TTL_MINUTES", "")
	t.Setenv("TTL_SWEEP_INTERVAL", "")
	t.Setenv("TTL_SWEEP_BATCH_SIZE", "")
	t.Setenv("DEFAULT_STORE_ID", "")
	t.Setenv("STORE_ID", "")
	t.Setenv("CORS_ALLOWED_ORIGINS", "")
	t.Setenv("CORS_ORIGINS", "")
	t.Setenv("DATABASE_URL", "")
	t.Setenv("DB_USER", "")
	t.Setenv("DB_PASSWORD", "")
	t.Setenv("DB_HOST", "")
	t.Setenv("DB_PORT", "")
	t.Setenv("DB_NAME", "")
	t.Setenv("POSTGRES_USER", "")
	t.Setenv("POSTGRES_PASSWORD", "")
	t.Setenv("POSTGRES_HOST", "")
	t.Setenv("POSTGRES_PORT", "")
	t.Setenv("POSTGRES_DB", "")
	t.Setenv("HMAC_SECRET", "")
	t.Setenv("WEBHOOK_HMAC_SECRET", "")
	t.Setenv("EXIT_QR_SIGNING_SECRET", "")
	t.Setenv("VIETQR_BASE_URL", "")
	t.Setenv("VIETQR_BANK_ID", "")
	t.Setenv("VIETQR_ACCOUNT_NO", "")
	t.Setenv("VIETQR_ACCOUNT_NAME", "")

	cfg := config.Load()

	if cfg.Port != "8080" {
		t.Errorf("expected default port 8080, got %s", cfg.Port)
	}
	if cfg.OrderTTL != domain.DefaultOrderTTL {
		t.Errorf("expected default OrderTTL %v, got %v", domain.DefaultOrderTTL, cfg.OrderTTL)
	}
	if cfg.TTLSweepInterval != domain.DefaultTTLSweepInterval {
		t.Errorf("expected default TTLSweepInterval %v, got %v", domain.DefaultTTLSweepInterval, cfg.TTLSweepInterval)
	}
	if cfg.TTLSweepBatchSize != domain.DefaultTTLSweepBatchSize {
		t.Errorf("expected default TTLSweepBatchSize %d, got %d", domain.DefaultTTLSweepBatchSize, cfg.TTLSweepBatchSize)
	}
	if cfg.DefaultStoreID != domain.DefaultStoreID {
		t.Errorf("expected default StoreID %s, got %s", domain.DefaultStoreID, cfg.DefaultStoreID)
	}
	if cfg.CORSAllowedOrigins != "*" {
		t.Errorf("expected default CORS origin *, got %s", cfg.CORSAllowedOrigins)
	}
	expectedDefaultDB := "postgres://postgres@localhost:5432/smart_checkout?sslmode=disable"
	if cfg.DatabaseURL != expectedDefaultDB {
		t.Errorf("expected default DatabaseURL %s, got %s", expectedDefaultDB, cfg.DatabaseURL)
	}
	if cfg.VietQRBaseURL != "" {
		t.Errorf("expected empty default VietQRBaseURL when unset, got %s", cfg.VietQRBaseURL)
	}
	if cfg.WebhookHMACSecret == "" {
		t.Errorf("expected ephemeral dev webhook secret in development mode")
	}
	if cfg.ExitQRSigningSecret != cfg.WebhookHMACSecret {
		t.Errorf("expected ExitQRSigningSecret to fallback to WebhookHMACSecret in dev")
	}

	// Default validation in development mode should pass
	if err := cfg.Validate(); err != nil {
		t.Errorf("expected validation to pass in development, got: %v", err)
	}
}

func TestConfig_EnvOverrides_Legacy(t *testing.T) {
	t.Setenv("SKIP_DOTENV", "1")
	t.Setenv("PORT", "9090")
	t.Setenv("ENV", "staging")
	t.Setenv("ORDER_TTL", "10m")
	t.Setenv("ORDER_TTL_MINUTES", "")
	t.Setenv("TTL_SWEEP_INTERVAL", "15s")
	t.Setenv("TTL_SWEEP_BATCH_SIZE", "50")
	t.Setenv("DEFAULT_STORE_ID", "STORE-99")
	t.Setenv("STORE_ID", "")
	t.Setenv("CORS_ALLOWED_ORIGINS", "https://checkout.example.com")
	t.Setenv("CORS_ORIGINS", "")
	t.Setenv("DATABASE_URL", "postgres://user:pass@remote:5432/legacy_db?sslmode=require")

	cfg := config.Load()

	if cfg.Port != "9090" {
		t.Errorf("expected port 9090, got %s", cfg.Port)
	}
	if cfg.OrderTTL != 10*time.Minute {
		t.Errorf("expected OrderTTL 10m, got %v", cfg.OrderTTL)
	}
	if cfg.TTLSweepInterval != 15*time.Second {
		t.Errorf("expected TTLSweepInterval 15s, got %v", cfg.TTLSweepInterval)
	}
	if cfg.TTLSweepBatchSize != 50 {
		t.Errorf("expected TTLSweepBatchSize 50, got %d", cfg.TTLSweepBatchSize)
	}
	if cfg.DefaultStoreID != "STORE-99" {
		t.Errorf("expected StoreID STORE-99, got %s", cfg.DefaultStoreID)
	}
	if cfg.CORSAllowedOrigins != "https://checkout.example.com" {
		t.Errorf("expected CORS origin https://checkout.example.com, got %s", cfg.CORSAllowedOrigins)
	}
	if cfg.DatabaseURL != "postgres://user:pass@remote:5432/legacy_db?sslmode=require" {
		t.Errorf("expected DatabaseURL override, got %s", cfg.DatabaseURL)
	}
}

func TestConfig_EnvOverrides_DevOps(t *testing.T) {
	t.Setenv("SKIP_DOTENV", "1")
	t.Setenv("STORE_ID", "STORE-HCMUS-01")
	t.Setenv("DEFAULT_STORE_ID", "")
	t.Setenv("ORDER_TTL_MINUTES", "8")
	t.Setenv("ORDER_TTL", "")
	t.Setenv("CORS_ORIGINS", "http://localhost:8081,http://localhost:19006")
	t.Setenv("CORS_ALLOWED_ORIGINS", "")
	t.Setenv("WEBHOOK_HMAC_SECRET", "custom-webhook-secret-key-123456")
	t.Setenv("EXIT_QR_SIGNING_SECRET", "custom-exit-secret-key-654321")
	t.Setenv("VIETQR_BASE_URL", "https://custom.vietqr.io/api")

	// Dynamic database URL construction
	t.Setenv("DATABASE_URL", "")
	t.Setenv("DB_USER", "app_user")
	t.Setenv("DB_PASSWORD", "app_pass")
	t.Setenv("DB_HOST", "db.internal")
	t.Setenv("DB_PORT", "5433")
	t.Setenv("DB_NAME", "smart_checkout_prod")
	t.Setenv("DB_SSLMODE", "require")

	cfg := config.Load()

	if cfg.DefaultStoreID != "STORE-HCMUS-01" {
		t.Errorf("expected STORE_ID STORE-HCMUS-01, got %s", cfg.DefaultStoreID)
	}
	if cfg.OrderTTL != 8*time.Minute {
		t.Errorf("expected OrderTTL 8m, got %v", cfg.OrderTTL)
	}
	if cfg.CORSAllowedOrigins != "http://localhost:8081,http://localhost:19006" {
		t.Errorf("expected CORS_ORIGINS override, got %s", cfg.CORSAllowedOrigins)
	}
	if cfg.WebhookHMACSecret != "custom-webhook-secret-key-123456" {
		t.Errorf("expected WebhookHMACSecret override, got %s", cfg.WebhookHMACSecret)
	}
	if cfg.ExitQRSigningSecret != "custom-exit-secret-key-654321" {
		t.Errorf("expected ExitQRSigningSecret override, got %s", cfg.ExitQRSigningSecret)
	}
	if cfg.VietQRBaseURL != "https://custom.vietqr.io/api" {
		t.Errorf("expected VietQRBaseURL override, got %s", cfg.VietQRBaseURL)
	}
	expectedDB := "postgres://app_user:app_pass@db.internal:5433/smart_checkout_prod?sslmode=require"
	if cfg.DatabaseURL != expectedDB {
		t.Errorf("expected dynamic DatabaseURL %s, got %s", expectedDB, cfg.DatabaseURL)
	}
}

func TestConfig_Precedence(t *testing.T) {
	t.Setenv("SKIP_DOTENV", "1")
	// Both new and legacy are set -> new DevOps conventions take precedence
	t.Setenv("STORE_ID", "NEW-STORE-01")
	t.Setenv("DEFAULT_STORE_ID", "OLD-STORE-01")

	t.Setenv("ORDER_TTL_MINUTES", "7")
	t.Setenv("ORDER_TTL", "15m")

	t.Setenv("CORS_ORIGINS", "https://new.frontend.com")
	t.Setenv("CORS_ALLOWED_ORIGINS", "https://old.frontend.com")

	t.Setenv("WEBHOOK_HMAC_SECRET", "new-webhook-hmac-secret")
	t.Setenv("HMAC_SECRET", "old-hmac-secret")

	// DATABASE_URL directly overrides component DB_* variables when provided
	t.Setenv("DATABASE_URL", "postgres://direct:conn@db:5432/main?sslmode=disable")
	t.Setenv("DB_NAME", "ignored_dbname")

	cfg := config.Load()

	if cfg.DefaultStoreID != "NEW-STORE-01" {
		t.Errorf("expected STORE_ID to take precedence, got %s", cfg.DefaultStoreID)
	}
	if cfg.OrderTTL != 7*time.Minute {
		t.Errorf("expected ORDER_TTL_MINUTES to take precedence, got %v", cfg.OrderTTL)
	}
	if cfg.CORSAllowedOrigins != "https://new.frontend.com" {
		t.Errorf("expected CORS_ORIGINS to take precedence, got %s", cfg.CORSAllowedOrigins)
	}
	if cfg.WebhookHMACSecret != "new-webhook-hmac-secret" {
		t.Errorf("expected WEBHOOK_HMAC_SECRET to take precedence, got %s", cfg.WebhookHMACSecret)
	}
	if cfg.DatabaseURL != "postgres://direct:conn@db:5432/main?sslmode=disable" {
		t.Errorf("expected direct DATABASE_URL to take precedence, got %s", cfg.DatabaseURL)
	}
}

func setTestEnvs(t *testing.T, envs map[string]string) {
	t.Helper()
	t.Setenv("SKIP_DOTENV", "1")
	for k, v := range envs {
		t.Setenv(k, v)
	}
}

func TestConfig_Validation(t *testing.T) {
	cases := []struct {
		name    string
		envs    map[string]string
		wantErr bool
	}{
		{
			name: "missing secrets and vietqr in production",
			envs: map[string]string{
				"ENV": "production", "HMAC_SECRET": "", "WEBHOOK_HMAC_SECRET": "", "EXIT_QR_SIGNING_SECRET": "",
				"VIETQR_BANK_ID": "", "VIETQR_ACCOUNT_NO": "", "VIETQR_ACCOUNT_NAME": "",
			},
			wantErr: true,
		},
		{
			name: "missing vietqr with secrets in production",
			envs: map[string]string{
				"ENV": "production", "WEBHOOK_HMAC_SECRET": "super-secure-production-hmac-secret-64-bytes",
				"EXIT_QR_SIGNING_SECRET": "super-secure-production-exit-secret-64-bytes",
				"VIETQR_BANK_ID":         "", "VIETQR_ACCOUNT_NO": "", "VIETQR_ACCOUNT_NAME": "",
			},
			wantErr: true,
		},
		{
			name: "valid production config",
			envs: map[string]string{
				"ENV": "production", "WEBHOOK_HMAC_SECRET": "super-secure-production-hmac-secret-64-bytes",
				"EXIT_QR_SIGNING_SECRET": "super-secure-production-exit-secret-64-bytes",
				"VIETQR_BANK_ID":         "970436", "VIETQR_ACCOUNT_NO": "1234567890", "VIETQR_ACCOUNT_NAME": "TEST MERCHANT",
			},
			wantErr: false,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			setTestEnvs(t, tc.envs)
			err := config.Load().Validate()
			if (err != nil) != tc.wantErr {
				t.Errorf("Validate() err=%v, wantErr=%v", err, tc.wantErr)
			}
		})
	}
}

func TestConfig_EdgeCases(t *testing.T) {
	setTestEnvs(t, map[string]string{
		"ORDER_TTL_MINUTES":  "0",
		"ORDER_TTL":          "-5m",
		"TTL_SWEEP_INTERVAL": "not-a-duration",
		"DB_MAX_CONNS":       "bad-int",
	})

	cfg := config.Load()
	if cfg.OrderTTL != domain.DefaultOrderTTL || cfg.TTLSweepInterval != domain.DefaultTTLSweepInterval || cfg.DBMaxConns != 25 {
		t.Errorf("unexpected fallbacks: OrderTTL=%v Sweep=%v MaxConns=%d", cfg.OrderTTL, cfg.TTLSweepInterval, cfg.DBMaxConns)
	}

	for _, tc := range []struct {
		name   string
		mutate func(*config.Config)
	}{
		{"out-of-range port", func(c *config.Config) { c.Port = "99999" }},
		{"DBMaxConns < DBMinConns", func(c *config.Config) { c.DBMinConns = 10; c.DBMaxConns = 5 }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			copyCfg := *cfg
			tc.mutate(&copyCfg)
			if err := copyCfg.Validate(); err == nil {
				t.Errorf("expected Validate() error for %s", tc.name)
			}
		})
	}
}

func TestConfig_DotEnvParsing(t *testing.T) {
	tmpDir := t.TempDir()
	envContent := "" +
		"# Full line comment\n" +
		"PORT=9191 # inline comment\n" +
		"WEBHOOK_HMAC_SECRET=\"sec=ret#with=equals#hash\" # trailing comment\n" +
		"EXIT_QR_SIGNING_SECRET='single#quoted=val'\n" +
		"DEFAULT_STORE_ID=\"'KEEP-INNER'\"\n" +
		"VIETQR_ACCOUNT_NAME=SMART#NO_SPACE\n"
	if err := os.WriteFile(filepath.Join(tmpDir, ".env"), []byte(envContent), 0o600); err != nil {
		t.Fatalf("failed writing temp .env: %v", err)
	}

	origWD, err := os.Getwd()
	if err != nil {
		t.Fatalf("getwd failed: %v", err)
	}
	if err := os.Chdir(tmpDir); err != nil {
		t.Fatalf("chdir failed: %v", err)
	}
	t.Cleanup(func() { _ = os.Chdir(origWD) })

	t.Setenv("SKIP_DOTENV", "")
	for _, k := range []string{"PORT", "WEBHOOK_HMAC_SECRET", "HMAC_SECRET", "EXIT_QR_SIGNING_SECRET", "STORE_ID", "DEFAULT_STORE_ID", "VIETQR_ACCOUNT_NAME"} {
		t.Setenv(k, "")
		_ = os.Unsetenv(k)
	}

	cfg := config.Load()
	if cfg.Port != "9191" {
		t.Errorf("expected PORT 9191 (inline comment stripped), got %q", cfg.Port)
	}
	if cfg.WebhookHMACSecret != "sec=ret#with=equals#hash" {
		t.Errorf("expected quoted secret preserved, got %q", cfg.WebhookHMACSecret)
	}
	if cfg.ExitQRSigningSecret != "single#quoted=val" {
		t.Errorf("expected single-quoted secret preserved, got %q", cfg.ExitQRSigningSecret)
	}
	if cfg.DefaultStoreID != "'KEEP-INNER'" {
		t.Errorf("expected only outer quote pair stripped, got %q", cfg.DefaultStoreID)
	}
	if cfg.VietQRAccountName != "SMART#NO_SPACE" {
		t.Errorf("expected # without leading space preserved, got %q", cfg.VietQRAccountName)
	}
}
