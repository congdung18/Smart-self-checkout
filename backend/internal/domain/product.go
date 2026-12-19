package domain

import "context"

const MaxBarcodeChars = 64

type Product struct {
	Barcode  string `json:"barcode"`
	Name     string `json:"name"`
	Price    int    `json:"price"` // Integer VND
	Stock    int    `json:"stock"`
	ImageURL string `json:"image_url,omitempty"`
	IsActive bool   `json:"is_active"`
}

type ProductRepository interface {
	GetByBarcode(ctx context.Context, barcode string) (*Product, error)
	DecrementStock(ctx context.Context, barcode string, quantity int) error
}
