package main

import (
	"bufio"
	"bytes"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"time"
)

type cliConfig struct {
	apiURL  string
	orderID string
	amount  int
	mode    string
	txnID   string
}

type webhookRequest struct {
	OrderID       string `json:"order_id"`
	Amount        int    `json:"amount"`
	TransactionID string `json:"transaction_id"`
}

type bypassRequest struct {
	Provider string `json:"provider"`
}

func main() {
	loadDotEnvIfPresent(".env", "../.env")
	if err := run(os.Args[1:], os.Getenv, os.Stdout); err != nil {
		fmt.Fprintf(os.Stderr, "sim-webhook error: %v\n", err)
		os.Exit(1)
	}
}

func run(args []string, getenv func(string) string, out io.Writer) error {
	cfg, err := parseFlags(args, getenv, out)
	if err != nil {
		return err
	}

	client := &http.Client{Timeout: 10 * time.Second}

	switch cfg.mode {
	case "webhook":
		secret := firstNonEmpty(getenv("WEBHOOK_HMAC_SECRET"), getenv("HMAC_SECRET"))
		if secret == "" {
			return errors.New("WEBHOOK_HMAC_SECRET (or HMAC_SECRET) must be set for --mode webhook")
		}
		if cfg.amount <= 0 {
			return errors.New("--amount must be > 0 in VND for --mode webhook")
		}
		txnID := cfg.txnID
		if txnID == "" {
			txnID, err = generateRandomTxnID()
			if err != nil {
				return fmt.Errorf("generate transaction id: %w", err)
			}
		}

		rawBody, err := json.Marshal(webhookRequest{
			OrderID:       cfg.orderID,
			Amount:        cfg.amount,
			TransactionID: txnID,
		})
		if err != nil {
			return err
		}

		sig := computeHMACSHA256Hex(rawBody, secret)
		url := strings.TrimRight(cfg.apiURL, "/") + "/webhooks/payment"
		req, err := http.NewRequest(http.MethodPost, url, bytes.NewReader(rawBody))
		if err != nil {
			return err
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-Signature", sig)

		return executeAndPrint(client, req, out)

	case "bypass":
		rawBody, err := json.Marshal(bypassRequest{Provider: "SIMULATED"})
		if err != nil {
			return err
		}
		url := strings.TrimRight(cfg.apiURL, "/") + "/orders/" + cfg.orderID + "/pay"
		req, err := http.NewRequest(http.MethodPost, url, bytes.NewReader(rawBody))
		if err != nil {
			return err
		}
		req.Header.Set("Content-Type", "application/json")

		return executeAndPrint(client, req, out)

	default:
		return fmt.Errorf("unsupported --mode %q (want webhook or bypass)", cfg.mode)
	}
}

func parseFlags(args []string, getenv func(string) string, out io.Writer) (cliConfig, error) {
	fs := flag.NewFlagSet("sim-webhook", flag.ContinueOnError)
	fs.SetOutput(out)

	var cfg cliConfig
	defaultAPI := firstNonEmpty(getenv("EXPO_PUBLIC_API_URL"), getenv("TEST_API_URL"))
	fs.StringVar(&cfg.apiURL, "api", defaultAPI, "Base API URL including /api/v1 (env: EXPO_PUBLIC_API_URL or TEST_API_URL)")
	fs.StringVar(&cfg.orderID, "order", "", "Order ID to confirm payment for (required)")
	fs.IntVar(&cfg.amount, "amount", 0, "Order total in integer VND (required for --mode webhook)")
	fs.StringVar(&cfg.mode, "mode", "webhook", "Payment simulation mode: webhook | bypass")
	fs.StringVar(&cfg.txnID, "txn", "", "Transaction ID for --mode webhook (auto-generated if omitted)")

	fs.Usage = func() {
		fmt.Fprintln(out, "Usage: go run ./cmd/sim-webhook --order <ORD-...> [--amount <VND>] [--mode webhook|bypass] [--api <URL>] [--txn <TXN-...>]")
		fs.PrintDefaults()
	}

	if err := fs.Parse(args); err != nil {
		return cliConfig{}, err
	}
	if cfg.apiURL == "" {
		return cliConfig{}, errors.New("--api or EXPO_PUBLIC_API_URL / TEST_API_URL must be set")
	}
	if cfg.orderID == "" {
		return cliConfig{}, errors.New("--order is required")
	}
	return cfg, nil
}

func executeAndPrint(client *http.Client, req *http.Request, out io.Writer) error {
	resp, err := client.Do(req)
	if err != nil {
		return fmt.Errorf("request %s %s failed: %w", req.Method, req.URL.String(), err)
	}
	defer resp.Body.Close()

	bodyBytes, err := io.ReadAll(resp.Body)
	if err != nil {
		return fmt.Errorf("read response: %w", err)
	}

	fmt.Fprintf(out, "HTTP %d (%s %s)\n%s\n", resp.StatusCode, req.Method, req.URL.Path, strings.TrimSpace(string(bodyBytes)))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("server returned HTTP %d", resp.StatusCode)
	}
	return nil
}

func computeHMACSHA256Hex(rawBody []byte, secret string) string {
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write(rawBody)
	return hex.EncodeToString(mac.Sum(nil))
}

func generateRandomTxnID() (string, error) {
	buf := make([]byte, 6)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	return "TXN-SIM-" + strings.ToUpper(hex.EncodeToString(buf)), nil
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if strings.TrimSpace(v) != "" {
			return strings.TrimSpace(v)
		}
	}
	return ""
}

// loadDotEnvIfPresent loads unset KEY=VALUE pairs from local .env files for classroom demos.
func loadDotEnvIfPresent(paths ...string) {
	for _, p := range paths {
		f, err := os.Open(p)
		if err != nil {
			continue
		}
		scanner := bufio.NewScanner(f)
		for scanner.Scan() {
			line := strings.TrimSpace(scanner.Text())
			if line == "" || strings.HasPrefix(line, "#") {
				continue
			}
			k, v, ok := strings.Cut(line, "=")
			if !ok {
				continue
			}
			k = strings.TrimSpace(k)
			v = strings.Trim(strings.TrimSpace(v), `"'`)
			if k != "" && os.Getenv(k) == "" {
				_ = os.Setenv(k, v)
			}
		}
		_ = f.Close()
		return
	}
}
