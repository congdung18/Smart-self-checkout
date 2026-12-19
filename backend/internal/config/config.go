package config

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"log"
	"net"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"smart-self-checkout/internal/domain"
)

const (
	envDevelopment = "development"
	envProduction  = "production"

	defaultPort        = "8080"
	defaultCORSOrigins = "*"
	minTCPPort         = 1
	maxTCPPort         = 65535

	defaultDBUser        = "postgres"
	defaultDBHost        = "localhost"
	defaultDBPort        = "5432"
	defaultDBName        = "smart_checkout"
	defaultDBSSLMode     = "disable"
	defaultDBMaxConns    = 25
	defaultDBMinConns    = 5
	defaultDBMaxConnLife = 1 * time.Hour
	defaultDBMaxConnIdle = 15 * time.Minute

	defaultHTTPTimeout     = 10 * time.Second
	defaultHTTPIdleTimeout = 60 * time.Second
	defaultShutdownTimeout = 5 * time.Second

	ephemeralSecretBytes       = 32
	defaultExitQRTTL           = 30 * time.Minute
	defaultExitScanMaxDuration = 120 * time.Second
	defaultExitMaxScanItems    = 500
	defaultExitTxTimeout       = 3 * time.Second
	ApplicationPhase           = "Phase 2: Exit Conveyor Simulator"

	MaxJSONPayloadBytes = 1 << 20
	// Reserve 4 KiB for the signed token and JSON fields. Each barcode can
	// use two escaped UTF-16 code units per rune, plus quotes and a comma.
	finishEnvelopeBytes    = 4 << 10
	maxEncodedBarcodeBytes = domain.MaxBarcodeChars*len(`\uD800\uDC00`) + len(`"",`)
	MaxExitScanItems       = (MaxJSONPayloadBytes - finishEnvelopeBytes) / maxEncodedBarcodeBytes
)

type Config struct {
	// Environment
	Env                 string
	EnableDemoPayment   bool
	EnableExitSimulator bool
	ExitQRTTL           time.Duration
	ExitScanMaxDuration time.Duration
	ExitMaxScanItems    int
	ExitTxTimeout       time.Duration

	// Server & Network
	Port               string
	CORSAllowedOrigins string
	ReadTimeout        time.Duration
	WriteTimeout       time.Duration
	IdleTimeout        time.Duration
	ShutdownTimeout    time.Duration

	// Database
	DatabaseURL       string
	DBMaxConns        int
	DBMinConns        int
	DBMaxConnLifetime time.Duration
	DBMaxConnIdleTime time.Duration

	// Business Defaults & TTL
	OrderTTL          time.Duration
	TTLSweepInterval  time.Duration
	TTLSweepBatchSize int
	DefaultStoreID    string

	// Security & Payment
	HMACSecret          string
	WebhookHMACSecret   string
	ExitQRSigningSecret string
	VietQRBaseURL       string
	VietQRBankID        string
	VietQRAccountNo     string
	VietQRAccountName   string
}

// loadDotEnv tự động quét và nạp file .env vào môi trường khi chạy trực tiếp trên host machine
func loadDotEnv() {
	if os.Getenv("SKIP_DOTENV") == "1" {
		return
	}
	candidates := []string{".env", "../.env", "../../.env"}
	for _, path := range candidates {
		data, err := os.ReadFile(path)
		if err != nil {
			continue
		}
		lines := strings.Split(string(data), "\n")
		for _, line := range lines {
			key, val, ok := parseDotEnvLine(line)
			if !ok {
				continue
			}
			if _, exists := os.LookupEnv(key); !exists {
				_ = os.Setenv(key, val)
			}
		}
		break
	}
}

func parseDotEnvLine(line string) (string, string, bool) {
	line = strings.TrimSpace(line)
	if line == "" || strings.HasPrefix(line, "#") {
		return "", "", false
	}
	parts := strings.SplitN(line, "=", 2)
	if len(parts) != 2 {
		return "", "", false
	}
	key := strings.TrimSpace(parts[0])
	if key == "" {
		return "", "", false
	}
	rawVal := strings.TrimSpace(parts[1])
	if rawVal == "" {
		return key, "", true
	}

	// Nếu bọc bởi "..." hoặc '...' thì chỉ bỏ đúng 1 cặp quote ngoài cùng và bỏ comment phía sau (nếu có)
	if rawVal[0] == '"' || rawVal[0] == '\'' {
		quote := rawVal[0]
		if end := strings.IndexByte(rawVal[1:], quote); end >= 0 {
			return key, rawVal[1 : 1+end], true
		}
	}

	// Giá trị không bọc quote: chỉ coi '#' sau khoảng trắng là inline comment
	for _, marker := range []string{" #", "\t#"} {
		if idx := strings.Index(rawVal, marker); idx >= 0 {
			rawVal = rawVal[:idx]
			break
		}
	}
	return key, strings.TrimSpace(rawVal), true
}

// buildDatabaseURL xác định chuỗi kết nối PostgreSQL:
// Ưu tiên 1: DATABASE_URL nếu có giá trị.
// Ưu tiên 2: Tự động tổng hợp từ các biến DB_USER, DB_PASSWORD, DB_HOST, DB_PORT, DB_NAME (hoặc biến POSTGRES_*).
func buildDatabaseURL() string {
	if raw := os.Getenv("DATABASE_URL"); strings.TrimSpace(raw) != "" {
		return strings.TrimSpace(raw)
	}

	user := getEnvFirstWithDefault(defaultDBUser, "DB_USER", "POSTGRES_USER")
	password := getEnvFirst("DB_PASSWORD", "POSTGRES_PASSWORD")
	host := getEnvFirstWithDefault(defaultDBHost, "DB_HOST", "POSTGRES_HOST")
	port := getEnvFirstWithDefault(defaultDBPort, "DB_PORT", "POSTGRES_PORT")
	name := getEnvFirstWithDefault(defaultDBName, "DB_NAME", "POSTGRES_DB")
	sslmode := getEnvFirstWithDefault(defaultDBSSLMode, "DB_SSLMODE", "POSTGRES_SSLMODE")

	u := &url.URL{
		Scheme: "postgres",
		Host:   net.JoinHostPort(host, port),
		Path:   "/" + name,
	}
	if password != "" {
		u.User = url.UserPassword(user, password)
	} else {
		u.User = url.User(user)
	}
	q := url.Values{}
	q.Set("sslmode", sslmode)
	u.RawQuery = q.Encode()

	return u.String()
}

// getOrderTTL xác định thời gian sống (TTL) của đơn hàng:
// Ưu tiên 1: ORDER_TTL_MINUTES (số nguyên phút, ví dụ: "5" -> 5m)
// Ưu tiên 2: ORDER_TTL (chuỗi duration, ví dụ: "5m" hoặc số giây)
// Mặc định: domain.DefaultOrderTTL (5m)
func getOrderTTL() time.Duration {
	if minStr := os.Getenv("ORDER_TTL_MINUTES"); minStr != "" {
		if minutes, err := strconv.Atoi(minStr); err == nil && minutes > 0 {
			return time.Duration(minutes) * time.Minute
		}
		log.Printf("Invalid integer for ORDER_TTL_MINUTES=%q, falling back to ORDER_TTL", minStr)
	}
	return getEnvDuration("ORDER_TTL", domain.DefaultOrderTTL)
}

func generateEphemeralSecret() string {
	b := make([]byte, ephemeralSecretBytes)
	if _, err := rand.Read(b); err != nil {
		return ""
	}
	return hex.EncodeToString(b)
}

func Load() *Config {
	loadDotEnv()

	env := getEnvFirstWithDefault(envDevelopment, "ENV")
	strict := isStrictEnv(env)
	port := getEnvFirstWithDefault(defaultPort, "PORT")
	corsOrigins := getEnvFirstWithDefault(defaultCORSOrigins, "CORS_ORIGINS", "CORS_ALLOWED_ORIGINS")
	storeID := getEnvFirstWithDefault(domain.DefaultStoreID, "STORE_ID", "DEFAULT_STORE_ID")

	dbURL := buildDatabaseURL()

	simulator := env == envDevelopment && os.Getenv("ENABLE_EXIT_SIMULATOR") == "true"
	webhookSecret := getEnvFirst("WEBHOOK_HMAC_SECRET", "HMAC_SECRET")
	if webhookSecret == "" && !simulator && !strict && env == envDevelopment {
		log.Println("WARNING: Neither WEBHOOK_HMAC_SECRET nor HMAC_SECRET set; generating ephemeral dev secret for this session")
		webhookSecret = generateEphemeralSecret()
	}

	exitQRSecret := getEnvFirst("EXIT_QR_SIGNING_SECRET")
	if exitQRSecret == "" && !simulator {
		exitQRSecret = webhookSecret
	}

	return &Config{
		Env:                env,
		Port:               port,
		CORSAllowedOrigins: corsOrigins,
		ReadTimeout:        getEnvDuration("HTTP_READ_TIMEOUT", defaultHTTPTimeout),
		WriteTimeout:       getEnvDuration("HTTP_WRITE_TIMEOUT", defaultHTTPTimeout),
		IdleTimeout:        getEnvDuration("HTTP_IDLE_TIMEOUT", defaultHTTPIdleTimeout),
		ShutdownTimeout:    getEnvDuration("SHUTDOWN_TIMEOUT", defaultShutdownTimeout),

		DatabaseURL:       dbURL,
		DBMaxConns:        getEnvInt("DB_MAX_CONNS", defaultDBMaxConns),
		DBMinConns:        getEnvInt("DB_MIN_CONNS", defaultDBMinConns),
		DBMaxConnLifetime: getEnvDuration("DB_MAX_CONN_LIFETIME", defaultDBMaxConnLife),
		DBMaxConnIdleTime: getEnvDuration("DB_MAX_CONN_IDLE_TIME", defaultDBMaxConnIdle),

		EnableDemoPayment:   env == envDevelopment && os.Getenv("ENABLE_DEMO_PAYMENT") == "true",
		EnableExitSimulator: simulator,
		ExitQRTTL:           exitDuration("EXIT_QR_TTL_MINUTES", time.Minute, defaultExitQRTTL),
		ExitScanMaxDuration: exitDuration("EXIT_SCAN_MAX_SECONDS", time.Second, defaultExitScanMaxDuration),
		ExitMaxScanItems:    exitMaxScanItems(),
		ExitTxTimeout:       exitDuration("EXIT_TX_TIMEOUT_SECONDS", time.Second, defaultExitTxTimeout),
		OrderTTL:            getOrderTTL(),
		TTLSweepInterval:    getEnvDuration("TTL_SWEEP_INTERVAL", domain.DefaultTTLSweepInterval),
		TTLSweepBatchSize:   getEnvInt("TTL_SWEEP_BATCH_SIZE", domain.DefaultTTLSweepBatchSize),
		DefaultStoreID:      storeID,

		HMACSecret:          webhookSecret,
		WebhookHMACSecret:   webhookSecret,
		ExitQRSigningSecret: exitQRSecret,
		VietQRBaseURL:       strings.TrimRight(getEnvFirst("VIETQR_BASE_URL"), "/"),
		VietQRBankID:        getEnvFirst("VIETQR_BANK_ID"),
		VietQRAccountNo:     getEnvFirst("VIETQR_ACCOUNT_NO"),
		VietQRAccountName:   getEnvFirst("VIETQR_ACCOUNT_NAME"),
	}
}

func exitMaxScanItems() int {
	raw := strings.TrimSpace(os.Getenv("EXIT_MAX_SCAN_ITEMS"))
	if raw == "" {
		return defaultExitMaxScanItems
	}
	n, err := strconv.ParseInt(raw, 10, 32)
	if err != nil {
		return 0
	}
	return int(n)
}

func exitDuration(key string, unit, fallback time.Duration) time.Duration {
	raw := strings.TrimSpace(os.Getenv(key))
	if raw == "" {
		return fallback
	}
	n, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || n <= 0 || n > int64(time.Duration(1<<63-1)/unit) {
		return 0
	}
	return time.Duration(n) * unit
}

func isStrictEnv(env string) bool {
	return env == envProduction || os.Getenv("STRICT_CONFIG") == "true"
}

// IsStrict reports whether strict configuration validation is active.
func (c *Config) IsStrict() bool {
	return isStrictEnv(c.Env)
}

// Validate kiểm tra tính hợp lệ của cấu hình
// Ở môi trường production hoặc khi STRICT_CONFIG=true, buộc phải có các secret/URL bắt buộc
func (c *Config) Validate() error {
	portNum, err := strconv.Atoi(c.Port)
	if err != nil || portNum < minTCPPort || portNum > maxTCPPort {
		return errors.New("PORT must be a valid TCP port (1-65535)")
	}
	if c.OrderTTL <= 0 {
		return errors.New("ORDER_TTL must be positive")
	}
	if c.ExitQRTTL <= 0 || c.ExitScanMaxDuration <= 0 || c.ExitTxTimeout <= 0 || c.ExitMaxScanItems <= 0 {
		return errors.New("EXIT_QR_TTL_MINUTES, EXIT_SCAN_MAX_SECONDS, EXIT_TX_TIMEOUT_SECONDS and EXIT_MAX_SCAN_ITEMS must be positive integers")
	}
	if c.EnableExitSimulator {
		if c.WebhookHMACSecret == "" || c.ExitQRSigningSecret == "" {
			return errors.New("exit simulator requires WEBHOOK_HMAC_SECRET (or HMAC_SECRET) and EXIT_QR_SIGNING_SECRET")
		}
		if c.WebhookHMACSecret == c.ExitQRSigningSecret {
			return errors.New("EXIT_QR_SIGNING_SECRET must differ from the webhook signing secret")
		}
		if c.ExitMaxScanItems > MaxExitScanItems {
			return fmt.Errorf("EXIT_MAX_SCAN_ITEMS must not exceed %d for the JSON payload limit", MaxExitScanItems)
		}
		if c.DefaultStoreID == "" || utf8.RuneCountInString(c.DefaultStoreID) > domain.DefaultMaxStoreIDLen {
			return domain.ErrInvalidStoreID
		}
	}
	if c.TTLSweepInterval <= 0 {
		return errors.New("TTL_SWEEP_INTERVAL must be positive")
	}
	if c.DBMaxConns < c.DBMinConns {
		return errors.New("DB_MAX_CONNS must be greater than or equal to DB_MIN_CONNS")
	}

	if c.IsStrict() {
		required := []struct {
			missing bool
			errMsg  string
		}{
			{c.WebhookHMACSecret == "", "WEBHOOK_HMAC_SECRET (or HMAC_SECRET) must be configured"},
			{c.ExitQRSigningSecret == "", "EXIT_QR_SIGNING_SECRET must be configured"},
			{c.DatabaseURL == "", "DATABASE_URL is required"},
			{c.VietQRBankID == "" || c.VietQRAccountNo == "" || c.VietQRAccountName == "", "VIETQR credentials (VIETQR_BANK_ID, VIETQR_ACCOUNT_NO, VIETQR_ACCOUNT_NAME) are required"},
		}
		for _, r := range required {
			if r.missing {
				return errors.New(r.errMsg)
			}
		}
	}
	return nil
}

func getEnvFirst(keys ...string) string {
	for _, k := range keys {
		if val := strings.TrimSpace(os.Getenv(k)); val != "" {
			return val
		}
	}
	return ""
}

func getEnvFirstWithDefault(defaultVal string, keys ...string) string {
	if val := getEnvFirst(keys...); val != "" {
		return val
	}
	return defaultVal
}

func getEnvDuration(key string, defaultVal time.Duration) time.Duration {
	valStr := os.Getenv(key)
	if valStr == "" {
		return defaultVal
	}
	if d, err := time.ParseDuration(valStr); err == nil {
		if d > 0 {
			return d
		}
		log.Printf("Non-positive duration for %s=%q, using default %v", key, valStr, defaultVal)
		return defaultVal
	}
	if sec, err := strconv.Atoi(valStr); err == nil {
		if sec > 0 {
			return time.Duration(sec) * time.Second
		}
		log.Printf("Non-positive integer seconds for %s=%q, using default %v", key, valStr, defaultVal)
		return defaultVal
	}
	log.Printf("Invalid duration for %s=%q, using default %v", key, valStr, defaultVal)
	return defaultVal
}

func getEnvInt(key string, defaultVal int) int {
	valStr := os.Getenv(key)
	if valStr == "" {
		return defaultVal
	}
	v, err := strconv.Atoi(valStr)
	if err != nil {
		log.Printf("Invalid integer for %s=%q, using default %d", key, valStr, defaultVal)
		return defaultVal
	}
	return v
}
