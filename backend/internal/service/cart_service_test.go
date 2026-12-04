package service_test

import (
	"context"
	"errors"
	"strings"
	"sync"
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
	mu          sync.Mutex
	carts       map[string]*domain.Cart
	items       map[string]map[string]int // cartID -> barcode -> qty
	prices      map[string]int
	inactive    map[string]bool
	cartCounter int
}

func newMockCartRepo() *mockCartRepo {
	return &mockCartRepo{
		carts:    make(map[string]*domain.Cart),
		items:    make(map[string]map[string]int),
		prices:   make(map[string]int),
		inactive: make(map[string]bool),
	}
}

func (m *mockCartRepo) CreateCart(ctx context.Context, storeID string) (*domain.Cart, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	id := "CRT-test"
	if m.cartCounter > 0 {
		id = "CRT-test-" + string(rune('a'+m.cartCounter))
	}
	m.cartCounter++
	c := &domain.Cart{
		ID:        id,
		StoreID:   storeID,
		Status:    domain.CartStatusActive,
		CreatedAt: time.Now(),
	}
	m.carts[c.ID] = c
	m.items[c.ID] = make(map[string]int)
	return c, nil
}

func (m *mockCartRepo) GetCart(ctx context.Context, cartID string) (*domain.Cart, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if c, ok := m.carts[cartID]; ok {
		copyCart := *c
		return &copyCart, nil
	}
	return nil, domain.ErrCartNotFound
}

func (m *mockCartRepo) GetCartSummary(ctx context.Context, cartID string) (*domain.CartSummary, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	c, ok := m.carts[cartID]
	if !ok {
		return nil, domain.ErrCartNotFound
	}
	var items []domain.CartItem
	var total int
	for barcode, qty := range m.items[cartID] {
		unitPrice := 10000
		if p, ok := m.prices[barcode]; ok {
			unitPrice = p
		}
		subtotal := unitPrice * qty
		total += subtotal
		items = append(items, domain.CartItem{
			CartID:    cartID,
			Barcode:   barcode,
			Name:      "Test Item",
			UnitPrice: unitPrice,
			Quantity:  qty,
			Subtotal:  subtotal,
			IsActive:  !m.inactive[barcode],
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

func (m *mockCartRepo) GetCartSummaryForUpdate(ctx context.Context, cartID string) (*domain.CartSummary, error) {
	return m.GetCartSummary(ctx, cartID)
}

func (m *mockCartRepo) AddItem(ctx context.Context, cartID, barcode string, quantity int) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, ok := m.items[cartID]; !ok {
		m.items[cartID] = make(map[string]int)
	}
	m.items[cartID][barcode] += quantity
	return nil
}

func (m *mockCartRepo) UpdateItemQuantity(ctx context.Context, cartID, barcode string, quantity int) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if quantity <= 0 {
		delete(m.items[cartID], barcode)
		return nil
	}
	m.items[cartID][barcode] = quantity
	return nil
}

func (m *mockCartRepo) RemoveItem(ctx context.Context, cartID, barcode string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.items[cartID], barcode)
	return nil
}

func (m *mockCartRepo) UpdateCartStatus(ctx context.Context, cartID string, status domain.CartStatus) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if c, ok := m.carts[cartID]; ok {
		c.Status = status
		return nil
	}
	return domain.ErrCartNotFound
}

func (m *mockCartRepo) MarkCartCheckedOut(ctx context.Context, cartID string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	c, ok := m.carts[cartID]
	if !ok {
		return domain.ErrCartNotFound
	}
	if c.Status != domain.CartStatusActive {
		return domain.ErrCartCheckedOut
	}
	c.Status = domain.CartStatusCheckedOut
	return nil
}

func (m *mockCartRepo) MarkCartAbandoned(ctx context.Context, cartID string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	c, ok := m.carts[cartID]
	if !ok {
		return domain.ErrCartNotFound
	}
	if c.Status != domain.CartStatusActive {
		return domain.ErrCartCheckedOut
	}
	c.Status = domain.CartStatusAbandoned
	return nil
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

func TestCartService_OverflowAndValidation(t *testing.T) {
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

	// 1. store_id > 32 chars -> ErrInvalidStoreID
	_, err := cartSvc.CreateCart(ctx, strings.Repeat("S", domain.DefaultMaxStoreIDLen+1))
	if !errors.Is(err, domain.ErrInvalidStoreID) {
		t.Fatalf("expected ErrInvalidStoreID, got %v", err)
	}

	cart, err := cartSvc.CreateCart(ctx, "STORE-01")
	if err != nil {
		t.Fatalf("CreateCart failed: %v", err)
	}

	// 2. Add valid quantity first
	if _, err := cartSvc.AddItem(ctx, cart.CartID, "8934588012112", 2); err != nil {
		t.Fatalf("initial AddItem failed: %v", err)
	}

	// 3. Add overflow quantity (300000 * 10000 > MaxInt32) -> ErrCartOverflow, cart remains intact
	if _, err := cartSvc.AddItem(ctx, cart.CartID, "8934588012112", 300000); !errors.Is(err, domain.ErrCartOverflow) {
		t.Fatalf("expected ErrCartOverflow on AddItem, got %v", err)
	}

	// 4. UpdateItemQuantity with overflow -> ErrCartOverflow, quantity remains 2
	if _, err := cartSvc.UpdateItemQuantity(ctx, cart.CartID, "8934588012112", 300000); !errors.Is(err, domain.ErrCartOverflow) {
		t.Fatalf("expected ErrCartOverflow on UpdateItemQuantity, got %v", err)
	}

	// 5. Cart still works normally afterwards
	summary, err := cartSvc.AddItem(ctx, cart.CartID, "8934588012112", 1)
	if err != nil {
		t.Fatalf("expected cart to remain usable after rejected overflow, got %v", err)
	}
	if summary.TotalAmount != 30000 {
		t.Errorf("expected total 30000 (qty 3), got %d", summary.TotalAmount)
	}

	// 6. Cumulative AddItem overflow (existing 3 + 214746 -> 214749 * 10000 > MaxInt32)
	if _, err := cartSvc.AddItem(ctx, cart.CartID, "8934588012112", 214746); !errors.Is(err, domain.ErrCartOverflow) {
		t.Fatalf("expected ErrCartOverflow on cumulative AddItem, got %v", err)
	}

	// 7. UpdateItemQuantity <= 0 removes item cleanly
	summary, err = cartSvc.UpdateItemQuantity(ctx, cart.CartID, "8934588012112", 0)
	if err != nil {
		t.Fatalf("expected remove via UpdateItemQuantity(0) to succeed, got %v", err)
	}
	if summary.TotalAmount != 0 || len(summary.Items) != 0 {
		t.Errorf("expected empty cart after quantity 0, got total=%d len=%d", summary.TotalAmount, len(summary.Items))
	}

	// 8. StoreID 32 ASCII/UTF-8 rune boundary vs 33-rune rejection
	for _, tc := range []struct {
		name    string
		storeID string
		wantErr error
	}{
		{"32 ASCII", strings.Repeat("A", domain.DefaultMaxStoreIDLen), nil},
		{"32 unicode runes", strings.Repeat("Ă", domain.DefaultMaxStoreIDLen), nil},
		{"33 unicode runes", strings.Repeat("Ă", domain.DefaultMaxStoreIDLen+1), domain.ErrInvalidStoreID},
	} {
		if _, err := cartSvc.CreateCart(ctx, tc.storeID); !errors.Is(err, tc.wantErr) {
			t.Fatalf("%s: expected err=%v, got %v", tc.name, tc.wantErr, err)
		}
	}
}

func TestCartService_EdgeCasesAndConcurrency(t *testing.T) {
	ctx := context.Background()
	pRepo := &mockProductRepo{
		products: map[string]*domain.Product{
			"8934588012112": {Barcode: "8934588012112", Name: "Trà Xanh", Price: 10000, Stock: 50, IsActive: true},
			"89345602":      {Barcode: "89345602", Name: "Aquafina", Price: 5000, Stock: 100, IsActive: true},
			"INACTIVE-01":   {Barcode: "INACTIVE-01", Name: "Ngưng bán", Price: 10000, Stock: 10, IsActive: false},
		},
	}
	cRepo := newMockCartRepo()
	cRepo.prices["8934588012112"] = 10000
	cRepo.prices["89345602"] = 5000
	txMgr := &mockTxManager{}
	cartSvc := service.NewCartService(cRepo, pRepo, service.WithCartTxManager(txMgr))

	// 1. Missing cart -> ErrCartNotFound
	if _, err := cartSvc.AddItem(ctx, "CRT-MISSING", "8934588012112", 1); !errors.Is(err, domain.ErrCartNotFound) {
		t.Errorf("expected ErrCartNotFound on missing cart, got %v", err)
	}

	cart, _ := cartSvc.CreateCart(ctx, "   ")
	if cart.StoreID != domain.DefaultStoreID {
		t.Errorf("expected whitespace store_id to default to %s, got %s", domain.DefaultStoreID, cart.StoreID)
	}

	// 2. Inactive product -> ErrProductInactive
	if _, err := cartSvc.AddItem(ctx, cart.CartID, "INACTIVE-01", 1); !errors.Is(err, domain.ErrProductInactive) {
		t.Errorf("expected ErrProductInactive, got %v", err)
	}

	// 3. AddItem qty <= 0 normalizes to 1; UpdateItem on missing barcode -> ErrNotFound
	sum, err := cartSvc.AddItem(ctx, cart.CartID, "8934588012112", -3)
	if err != nil || sum.TotalAmount != 10000 {
		t.Fatalf("expected qty <= 0 normalized to 1 (10000 VND), got err=%v total=%d", err, sum.TotalAmount)
	}
	if _, err := cartSvc.UpdateItemQuantity(ctx, cart.CartID, "89345602", 2); !errors.Is(err, domain.ErrNotFound) {
		t.Errorf("expected ErrNotFound updating absent barcode, got %v", err)
	}

	// 4. Multi-item sum overflow: 200,000 * 10,000 (2B) + 50,000 * 5,000 (250M) > MaxInt32
	if _, err := cartSvc.UpdateItemQuantity(ctx, cart.CartID, "8934588012112", 200000); err != nil {
		t.Fatalf("expected 2B total to succeed, got %v", err)
	}
	if _, err := cartSvc.AddItem(ctx, cart.CartID, "89345602", 50000); !errors.Is(err, domain.ErrCartOverflow) {
		t.Errorf("expected ErrCartOverflow on multi-item total overflow, got %v", err)
	}

	// 5. Concurrent AddItem overflow race with TxManager
	cartRace, _ := cartSvc.CreateCart(ctx, "STORE-01")
	start := make(chan struct{})
	errs := make(chan error, 5)
	var wg sync.WaitGroup
	for i := 0; i < 5; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			_, e := cartSvc.AddItem(ctx, cartRace.CartID, "8934588012112", 60000)
			errs <- e
		}()
	}
	close(start)
	wg.Wait()
	close(errs)
	var okCount, ovCount int
	for e := range errs {
		switch {
		case e == nil:
			okCount++
		case errors.Is(e, domain.ErrCartOverflow):
			ovCount++
		default:
			t.Fatalf("unexpected concurrent AddItem error: %v", e)
		}
	}
	if okCount != 3 || ovCount != 2 {
		t.Errorf("expected 3 ok and 2 overflow, got ok=%d ov=%d", okCount, ovCount)
	}

	// 6. Operations on ABANDONED and CHECKED_OUT carts
	if err := cartSvc.AbandonCart(ctx, cartRace.CartID); err != nil {
		t.Fatalf("AbandonCart failed: %v", err)
	}
	_ = cRepo.UpdateCartStatus(ctx, cart.CartID, domain.CartStatusCheckedOut)

	for _, tc := range []struct {
		name string
		fn   func() error
		want error
	}{
		{"AddItem abandoned", func() error { _, e := cartSvc.AddItem(ctx, cartRace.CartID, "89345602", 1); return e }, domain.ErrCartAbandoned},
		{"UpdateItem abandoned", func() error { _, e := cartSvc.UpdateItemQuantity(ctx, cartRace.CartID, "8934588012112", 1); return e }, domain.ErrCartAbandoned},
		{"RemoveItem abandoned", func() error { _, e := cartSvc.RemoveItem(ctx, cartRace.CartID, "8934588012112"); return e }, domain.ErrCartAbandoned},
		{"AbandonCart repeat", func() error { return cartSvc.AbandonCart(ctx, cartRace.CartID) }, domain.ErrCartAbandoned},
		{"UpdateItem checked out", func() error { _, e := cartSvc.UpdateItemQuantity(ctx, cart.CartID, "8934588012112", 1); return e }, domain.ErrCartCheckedOut},
		{"RemoveItem checked out", func() error { _, e := cartSvc.RemoveItem(ctx, cart.CartID, "8934588012112"); return e }, domain.ErrCartCheckedOut},
		{"AbandonCart checked out", func() error { return cartSvc.AbandonCart(ctx, cart.CartID) }, domain.ErrCartCheckedOut},
	} {
		if err := tc.fn(); !errors.Is(err, tc.want) {
			t.Errorf("%s: expected %v, got %v", tc.name, tc.want, err)
		}
	}

	// 7. Mid-session product deactivation: UpdateItemQuantity (>0) rejected, RemoveItem still allowed
	cDeact, _ := cartSvc.CreateCart(ctx, "STORE-01")
	if _, err := cartSvc.AddItem(ctx, cDeact.CartID, "8934588012112", 1); err != nil {
		t.Fatalf("AddItem failed: %v", err)
	}
	cRepo.mu.Lock()
	cRepo.inactive["8934588012112"] = true
	cRepo.mu.Unlock()
	if _, err := cartSvc.UpdateItemQuantity(ctx, cDeact.CartID, "8934588012112", 2); !errors.Is(err, domain.ErrProductInactive) {
		t.Errorf("expected ErrProductInactive on UpdateItemQuantity for deactivated product, got %v", err)
	}
	if _, err := cartSvc.RemoveItem(ctx, cDeact.CartID, "8934588012112"); err != nil {
		t.Errorf("expected RemoveItem on deactivated product to still succeed, got %v", err)
	}
}
