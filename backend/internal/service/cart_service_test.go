package service_test

import (
	"context"
	"testing"
	"time"

	"smart-self-checkout/internal/domain"
	"smart-self-checkout/internal/service"
)

// Mock ProductRepository
type mockProductRepo struct {
	products map[string]*domain.Product
}

func (m *mockProductRepo) GetByBarcode(ctx context.Context, barcode string) (*domain.Product, error) {
	if p, ok := m.products[barcode]; ok {
		return p, nil
	}
	return nil, domain.ErrProductNotFound
}

func (m *mockProductRepo) DecrementStock(ctx context.Context, barcode string, quantity int) error {
	if p, ok := m.products[barcode]; ok {
		p.Stock -= quantity
		return nil
	}
	return domain.ErrProductNotFound
}

// Mock CartRepository
type mockCartRepo struct {
	carts map[string]*domain.Cart
	items map[string]map[string]int // cartID -> barcode -> qty
}

func newMockCartRepo() *mockCartRepo {
	return &mockCartRepo{
		carts: make(map[string]*domain.Cart),
		items: make(map[string]map[string]int),
	}
}

func (m *mockCartRepo) CreateCart(ctx context.Context, storeID string) (*domain.Cart, error) {
	c := &domain.Cart{
		ID:        "CRT-test",
		StoreID:   storeID,
		Status:    domain.CartStatusActive,
		CreatedAt: time.Now(),
	}
	m.carts[c.ID] = c
	m.items[c.ID] = make(map[string]int)
	return c, nil
}

func (m *mockCartRepo) GetCart(ctx context.Context, cartID string) (*domain.Cart, error) {
	if c, ok := m.carts[cartID]; ok {
		return c, nil
	}
	return nil, domain.ErrCartNotFound
}

func (m *mockCartRepo) GetCartSummary(ctx context.Context, cartID string) (*domain.CartSummary, error) {
	c, err := m.GetCart(ctx, cartID)
	if err != nil {
		return nil, err
	}
	var items []domain.CartItem
	var total int
	for barcode, qty := range m.items[cartID] {
		unitPrice := 10000
		subtotal := unitPrice * qty
		total += subtotal
		items = append(items, domain.CartItem{
			CartID:    cartID,
			Barcode:   barcode,
			Name:      "Test Item",
			UnitPrice: unitPrice,
			Quantity:  qty,
			Subtotal:  subtotal,
		})
	}
	return &domain.CartSummary{
		CartID:      c.ID,
		StoreID:     c.StoreID,
		Status:      c.Status,
		Items:       items,
		TotalAmount: total,
	}, nil
}

func (m *mockCartRepo) AddItem(ctx context.Context, cartID, barcode string, quantity int) error {
	if _, ok := m.items[cartID]; !ok {
		m.items[cartID] = make(map[string]int)
	}
	m.items[cartID][barcode] += quantity
	return nil
}

func (m *mockCartRepo) UpdateItemQuantity(ctx context.Context, cartID, barcode string, quantity int) error {
	if quantity <= 0 {
		return m.RemoveItem(ctx, cartID, barcode)
	}
	m.items[cartID][barcode] = quantity
	return nil
}

func (m *mockCartRepo) RemoveItem(ctx context.Context, cartID, barcode string) error {
	delete(m.items[cartID], barcode)
	return nil
}

func (m *mockCartRepo) UpdateCartStatus(ctx context.Context, cartID string, status domain.CartStatus) error {
	if c, ok := m.carts[cartID]; ok {
		c.Status = status
		return nil
	}
	return domain.ErrCartNotFound
}

func TestCartService_Workflow(t *testing.T) {
	ctx := context.Background()

	pRepo := &mockProductRepo{
		products: map[string]*domain.Product{
			"8934588012112": {
				Barcode:  "8934588012112",
				Name:     "Trà Xanh Không Độ",
				Price:    10000,
				Stock:    50,
				IsActive: true,
			},
		},
	}
	cRepo := newMockCartRepo()
	cartSvc := service.NewCartService(cRepo, pRepo)

	// 1. Create cart
	cart, err := cartSvc.CreateCart(ctx, "STORE-01")
	if err != nil {
		t.Fatalf("CreateCart failed: %v", err)
	}
	if cart.CartID != "CRT-test" {
		t.Errorf("expected CRT-test, got %s", cart.CartID)
	}

	// 2. Add item
	summary, err := cartSvc.AddItem(ctx, cart.CartID, "8934588012112", 2)
	if err != nil {
		t.Fatalf("AddItem failed: %v", err)
	}
	if summary.TotalAmount != 20000 {
		t.Errorf("expected total 20000, got %d", summary.TotalAmount)
	}

	// 3. Update quantity
	summary, err = cartSvc.UpdateItemQuantity(ctx, cart.CartID, "8934588012112", 3)
	if err != nil {
		t.Fatalf("UpdateItemQuantity failed: %v", err)
	}
	if summary.TotalAmount != 30000 {
		t.Errorf("expected total 30000, got %d", summary.TotalAmount)
	}

	// 4. Remove item
	summary, err = cartSvc.RemoveItem(ctx, cart.CartID, "8934588012112")
	if err != nil {
		t.Fatalf("RemoveItem failed: %v", err)
	}
	if summary.TotalAmount != 0 || len(summary.Items) != 0 {
		t.Errorf("expected empty cart, got total %d", summary.TotalAmount)
	}

	// 5. Unknown barcode -> 404
	_, err = cartSvc.AddItem(ctx, cart.CartID, "9999999999999", 1)
	if err != domain.ErrProductNotFound {
		t.Errorf("expected ErrProductNotFound, got %v", err)
	}

	// 6. Checked out cart -> ErrCartCheckedOut
	_ = cRepo.UpdateCartStatus(ctx, cart.CartID, domain.CartStatusCheckedOut)
	_, err = cartSvc.AddItem(ctx, cart.CartID, "8934588012112", 1)
	if err != domain.ErrCartCheckedOut {
		t.Errorf("expected ErrCartCheckedOut, got %v", err)
	}
}

func TestCartService_Options(t *testing.T) {
	ctx := context.Background()
	pRepo := &mockProductRepo{products: make(map[string]*domain.Product)}
	cRepo := newMockCartRepo()

	customSvc := service.NewCartService(cRepo, pRepo, service.WithDefaultStoreID("STORE-CUSTOM"))
	cart, err := customSvc.CreateCart(ctx, "")
	if err != nil {
		t.Fatalf("CreateCart failed: %v", err)
	}
	if cart.StoreID != "STORE-CUSTOM" {
		t.Errorf("expected STORE-CUSTOM default store_id, got %s", cart.StoreID)
	}
}
