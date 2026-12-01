package config

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"log"
	"net"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"

	"smart-self-checkout/internal/domain"
)

type Config struct {
	// Environment
	Env string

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
			line = strings.TrimSpace(line)
			if line == "" || strings.HasPrefix(line, "#") {
				continue
			}
			parts := strings.SplitN(line, "=", 2)
			if len(parts) == 2 {
				key := strings.TrimSpace(parts[0])
				val := strings.TrimSpace(parts[1])
				val = strings.Trim(val, `"'`)
				if _, exists := os.LookupEnv(key); !exists {
					_ = os.Setenv(key, val)
				}
			}
		}
		break
	}
}

// buildDatabaseURL xác định chuỗi kết nối PostgreSQL:
// Ưu tiên 1: DATABASE_URL nếu có giá trị.
// Ưu tiên 2: Tự động tổng hợp từ các biến DB_USER, DB_PASSWORD, DB_HOST, DB_PORT, DB_NAME (hoặc biến POSTGRES_*).
func buildDatabaseURL() string {
	if raw := os.Getenv("DATABASE_URL"); strings.TrimSpace(raw) != "" {
		return strings.TrimSpace(raw)
	}

	user := getEnvFirstWithDefault("postgres", "DB_USER", "POSTGRES_USER")
	password := getEnvFirst("DB_PASSWORD", "POSTGRES_PASSWORD")
	host := getEnvFirstWithDefault("localhost", "DB_HOST", "POSTGRES_HOST")
	port := getEnvFirstWithDefault("5432", "DB_PORT", "POSTGRES_PORT")
	name := getEnvFirstWithDefault("smart_checkout", "DB_NAME", "POSTGRES_DB")
	sslmode := getEnvFirstWithDefault("disable", "DB_SSLMODE", "POSTGRES_SSLMODE")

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
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return ""
	}
	return hex.EncodeToString(b)
}

func Load() *Config {
	loadDotEnv()

	env := getEnvFirstWithDefault("development", "ENV")
	strict := env == "production" || os.Getenv("STRICT_CONFIG") == "true"
	port := getEnvFirstWithDefault("8080", "PORT")
	corsOrigins := getEnvFirstWithDefault("*", "CORS_ORIGINS", "CORS_ALLOWED_ORIGINS")
	storeID := getEnvFirstWithDefault(domain.DefaultStoreID, "STORE_ID", "DEFAULT_STORE_ID")

	dbURL := buildDatabaseURL()

	webhookSecret := getEnvFirst("WEBHOOK_HMAC_SECRET", "HMAC_SECRET")
	if webhookSecret == "" && !strict && env == "development" {
		log.Println("WARNING: Neither WEBHOOK_HMAC_SECRET nor HMAC_SECRET set; generating ephemeral dev secret for this session")
		webhookSecret = generateEphemeralSecret()
	}

	exitQRSecret := getEnvFirst("EXIT_QR_SIGNING_SECRET", "WEBHOOK_HMAC_SECRET", "HMAC_SECRET")
	if exitQRSecret == "" && !strict && env == "development" {
		exitQRSecret = webhookSecret
	}

	return &Config{
		Env:                env,
		Port:               port,
		CORSAllowedOrigins: corsOrigins,
		ReadTimeout:        getEnvDuration("HTTP_READ_TIMEOUT", 10*time.Second),
		WriteTimeout:       getEnvDuration("HTTP_WRITE_TIMEOUT", 10*time.Second),
		IdleTimeout:        getEnvDuration("HTTP_IDLE_TIMEOUT", 60*time.Second),
		ShutdownTimeout:    getEnvDuration("SHUTDOWN_TIMEOUT", 5*time.Second),

		DatabaseURL:       dbURL,
		DBMaxConns:        getEnvInt("DB_MAX_CONNS", 25),
		DBMinConns:        getEnvInt("DB_MIN_CONNS", 5),
		DBMaxConnLifetime: getEnvDuration("DB_MAX_CONN_LIFETIME", 1*time.Hour),
		DBMaxConnIdleTime: getEnvDuration("DB_MAX_CONN_IDLE_TIME", 15*time.Minute),

		OrderTTL:          getOrderTTL(),
		TTLSweepInterval:  getEnvDuration("TTL_SWEEP_INTERVAL", domain.DefaultTTLSweepInterval),
		TTLSweepBatchSize: getEnvInt("TTL_SWEEP_BATCH_SIZE", domain.DefaultTTLSweepBatchSize),
		DefaultStoreID:    storeID,

		HMACSecret:          webhookSecret,
		WebhookHMACSecret:   webhookSecret,
		ExitQRSigningSecret: exitQRSecret,
		VietQRBaseURL:       strings.TrimRight(getEnvFirst("VIETQR_BASE_URL"), "/"),
		VietQRBankID:        getEnvFirst("VIETQR_BANK_ID"),
		VietQRAccountNo:     getEnvFirst("VIETQR_ACCOUNT_NO"),
		VietQRAccountName:   getEnvFirst("VIETQR_ACCOUNT_NAME"),
	}
}

// Validate kiểm tra tính hợp lệ của cấu hình
// Ở môi trường production hoặc khi STRICT_CONFIG=true, buộc phải có các secret/URL bắt buộc
func (c *Config) Validate() error {
	strict := c.Env == "production" || os.Getenv("STRICT_CONFIG") == "true"
	if strict {
		if c.WebhookHMACSecret == "" {
			return errors.New("WEBHOOK_HMAC_SECRET (or HMAC_SECRET) must be configured")
		}
		if c.ExitQRSigningSecret == "" {
			return errors.New("EXIT_QR_SIGNING_SECRET must be configured")
		}
		if c.DatabaseURL == "" {
			return errors.New("DATABASE_URL is required")
		}
		if c.VietQRBankID == "" || c.VietQRAccountNo == "" || c.VietQRAccountName == "" {
			return errors.New("VIETQR credentials (VIETQR_BANK_ID, VIETQR_ACCOUNT_NO, VIETQR_ACCOUNT_NAME) are required")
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

func getEnv(key, defaultVal string) string {
	if val := os.Getenv(key); val != "" {
		return val
	}
	return defaultVal
}

func getEnvDuration(key string, defaultVal time.Duration) time.Duration {
	valStr := os.Getenv(key)
	if valStr == "" {
		return defaultVal
	}
	d, err := time.ParseDuration(valStr)
	if err == nil {
		return d
	}
	if sec, err := strconv.Atoi(valStr); err == nil {
		return time.Duration(sec) * time.Second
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
