package vietqr

import (
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"strings"

	"smart-self-checkout/internal/domain"
)

const (
	imagePathPattern        = "/%s-%s-compact2.png?amount=%d&addInfo=%s&accountName=%s"
	DefaultImageTemplate    = "https://img.vietqr.io/image" + imagePathPattern
	DefaultDeepLinkTemplate = "vietqr://pay?bank=%s&acc=%s&amount=%d&memo=%s"
)

type GeneratorOption func(*Generator)

func WithBaseURL(baseURL string) GeneratorOption {
	return func(g *Generator) {
		trimmed := strings.TrimRight(strings.TrimSpace(baseURL), "/")
		if trimmed != "" {
			g.imageTemplate = trimmed + imagePathPattern
		}
	}
}

func WithImageTemplate(tmpl string) GeneratorOption {
	return func(g *Generator) {
		if tmpl != "" {
			g.imageTemplate = tmpl
		}
	}
}

func WithDeepLinkTemplate(tmpl string) GeneratorOption {
	return func(g *Generator) {
		if tmpl != "" {
			g.deepLinkTemplate = tmpl
		}
	}
}

type Generator struct {
	bankID           string
	accountNo        string
	accountName      string
	imageTemplate    string
	deepLinkTemplate string
}

func NewGenerator(bankID, accountNo, accountName string, opts ...GeneratorOption) *Generator {
	g := &Generator{
		bankID:           bankID,
		accountNo:        accountNo,
		accountName:      accountName,
		imageTemplate:    DefaultImageTemplate,
		deepLinkTemplate: DefaultDeepLinkTemplate,
	}
	for _, opt := range opts {
		opt(g)
	}
	return g
}

// VietQR Quick Link accepts a BIN or bank alias and an alphanumeric account.
// https://www.vietqr.io/qr-dong
var (
	bankIDPattern  = regexp.MustCompile(`^([0-9]{6}|[A-Za-z][A-Za-z0-9]*)$`)
	accountPattern = regexp.MustCompile(`^[A-Za-z0-9]{1,19}$`)
)

func (g *Generator) Validate() error {
	if strings.TrimSpace(g.bankID) == "" || strings.TrimSpace(g.accountNo) == "" {
		return errors.New("VIETQR_BANK_ID and VIETQR_ACCOUNT_NO must be configured")
	}
	if !bankIDPattern.MatchString(g.bankID) {
		return errors.New("VIETQR_BANK_ID must be a 6-digit BIN or bank alias")
	}
	if !accountPattern.MatchString(g.accountNo) {
		return errors.New("VIETQR_ACCOUNT_NO must contain 1-19 ASCII letters or digits")
	}
	return nil
}

// Generate tạo VietQR image URL và banking deep link
func (g *Generator) Generate(orderID string, amount int) (*domain.VietQRInfo, error) {
	if err := g.Validate(); err != nil {
		return nil, err
	}
	memo := url.QueryEscape(orderID)
	accName := url.QueryEscape(g.accountName)

	qrURL := fmt.Sprintf(g.imageTemplate, g.bankID, g.accountNo, amount, memo, accName)
	deepLink := fmt.Sprintf(g.deepLinkTemplate, g.bankID, g.accountNo, amount, memo)

	return &domain.VietQRInfo{
		QRURL:    qrURL,
		DeepLink: deepLink,
	}, nil
}
