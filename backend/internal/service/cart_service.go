package service

import (
	"context"
	"fmt"

	"smart-self-checkout/internal/domain"
)

type CartServiceOption func(*CartService)

// WithDefaultStoreID tùy biến store_id mặc định khi tạo giỏ hàng không truyền store_id
func WithDefaultStoreID(storeID string) CartServiceOption {
	return func(s *CartService) {
		if storeID != "" {
			s.defaultStoreID = storeID
		}
	}
}

type CartService struct {
	cartRepo       domain.CartRepository
	productRepo    domain.ProductRepository
	defaultStoreID string
}

func NewCartService(
	cartRepo domain.CartRepository,
	productRepo domain.ProductRepository,
	opts ...CartServiceOption,
) *CartService {
	s := &CartService{
		cartRepo:       cartRepo,
		productRepo:    productRepo,
		defaultStoreID: domain.DefaultStoreID,
	}
	for _, opt := range opts {
		opt(s)
	}
	return s
}

func (s *CartService) CreateCart(ctx context.Context, storeID string) (*domain.CartSummary, error) {
	if storeID == "" {
		storeID = s.defaultStoreID
	}
	cart, err := s.cartRepo.CreateCart(ctx, storeID)
	if err != nil {
		return nil, fmt.Errorf("create cart error: %w", err)
	}

	return &domain.CartSummary{
		CartID:      cart.ID,
		StoreID:     cart.StoreID,
		Status:      cart.Status,
		Items:       []domain.CartItem{},
		TotalAmount: 0,
	}, nil
}

func (s *CartService) ensureCartActive(ctx context.Context, cartID string) error {
	cart, err := s.cartRepo.GetCart(ctx, cartID)
	if err != nil {
		return err
	}
	if cart.Status == domain.CartStatusCheckedOut {
		return domain.ErrCartCheckedOut
	}
	if cart.Status != domain.CartStatusActive {
		return domain.ErrCartAbandoned
	}
	return nil
}

func (s *CartService) AddItem(ctx context.Context, cartID, barcode string, quantity int) (*domain.CartSummary, error) {
	if quantity <= 0 {
		quantity = 1
	}

	product, err := s.productRepo.GetByBarcode(ctx, barcode)
	if err != nil {
		return nil, err
	}
	if !product.IsActive {
		return nil, domain.ErrProductInactive
	}

	if err := s.ensureCartActive(ctx, cartID); err != nil {
		return nil, err
	}

	if err := s.cartRepo.AddItem(ctx, cartID, barcode, quantity); err != nil {
		return nil, err
	}

	return s.cartRepo.GetCartSummary(ctx, cartID)
}

func (s *CartService) UpdateItemQuantity(ctx context.Context, cartID, barcode string, quantity int) (*domain.CartSummary, error) {
	if err := s.ensureCartActive(ctx, cartID); err != nil {
		return nil, err
	}

	if err := s.cartRepo.UpdateItemQuantity(ctx, cartID, barcode, quantity); err != nil {
		return nil, err
	}

	return s.cartRepo.GetCartSummary(ctx, cartID)
}

func (s *CartService) RemoveItem(ctx context.Context, cartID, barcode string) (*domain.CartSummary, error) {
	if err := s.ensureCartActive(ctx, cartID); err != nil {
		return nil, err
	}

	if err := s.cartRepo.RemoveItem(ctx, cartID, barcode); err != nil {
		return nil, err
	}

	return s.cartRepo.GetCartSummary(ctx, cartID)
}

func (s *CartService) AbandonCart(ctx context.Context, cartID string) error {
	if err := s.ensureCartActive(ctx, cartID); err != nil {
		return err
	}
	return s.cartRepo.UpdateCartStatus(ctx, cartID, domain.CartStatusAbandoned)
}
