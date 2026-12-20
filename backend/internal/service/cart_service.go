package service

import (
	"context"
	"fmt"
	"math"
	"strings"
	"unicode/utf8"

	"smart-self-checkout/internal/domain"
	"smart-self-checkout/pkg/exitqr"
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

// WithCartTxManager gắn TxManager để thao tác thêm/sửa item giỏ hàng chạy nguyên tử trong transaction
func WithCartTxManager(txManager domain.TxManager) CartServiceOption {
	return func(s *CartService) {
		s.txManager = txManager
	}
}

type CartService struct {
	cartRepo       domain.CartRepository
	productRepo    domain.ProductRepository
	txManager      domain.TxManager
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
	storeID = strings.TrimSpace(storeID)
	if storeID == "" {
		storeID = s.defaultStoreID
	}
	if utf8.RuneCountInString(storeID) > domain.DefaultMaxStoreIDLen {
		return nil, domain.ErrInvalidStoreID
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

func (s *CartService) execInTx(ctx context.Context, fn func(txCtx context.Context) error) error {
	if s.txManager != nil {
		return s.txManager.ExecTx(ctx, fn)
	}
	return fn(ctx)
}

func (s *CartService) ensureCartActiveSummary(ctx context.Context, cartID string) (*domain.CartSummary, error) {
	var (
		summary *domain.CartSummary
		err     error
	)
	if s.txManager != nil {
		summary, err = s.cartRepo.GetCartSummaryForUpdate(ctx, cartID)
	} else {
		summary, err = s.cartRepo.GetCartSummary(ctx, cartID)
	}
	if err != nil {
		return nil, err
	}
	if summary.Status == domain.CartStatusCheckedOut {
		return nil, domain.ErrCartCheckedOut
	}
	if summary.Status != domain.CartStatusActive {
		return nil, domain.ErrCartAbandoned
	}
	return summary, nil
}

// validateCartOverflow kiểm tra tràn số INT4 (PostgreSQL INT) trước khi ghi cart_items
func validateCartOverflow(summary *domain.CartSummary, barcode string, unitPrice int, targetQty int64) error {
	if targetQty > int64(math.MaxInt32) {
		return domain.ErrCartOverflow
	}
	price64 := int64(unitPrice)
	if price64 > 0 && targetQty > int64(math.MaxInt32)/price64 {
		return domain.ErrCartOverflow
	}
	newSubtotal := price64 * targetQty

	remaining := int64(math.MaxInt32) - newSubtotal
	for _, it := range summary.Items {
		if it.Barcode == barcode {
			continue
		}
		if int64(it.Subtotal) > remaining {
			return domain.ErrCartOverflow
		}
		remaining -= int64(it.Subtotal)
	}
	return nil
}

func (s *CartService) mutateCart(ctx context.Context, cartID string, fn func(txCtx context.Context, summary *domain.CartSummary) error) (*domain.CartSummary, error) {
	var updated *domain.CartSummary
	err := s.execInTx(ctx, func(txCtx context.Context) error {
		summary, err := s.ensureCartActiveSummary(txCtx, cartID)
		if err != nil {
			return err
		}
		if err := fn(txCtx, summary); err != nil {
			return err
		}
		updated, err = s.cartRepo.GetCartSummary(txCtx, cartID)
		return err
	})
	if err != nil {
		return nil, err
	}
	return updated, nil
}

func (s *CartService) AddItem(ctx context.Context, cartID, barcode string, quantity int) (*domain.CartSummary, error) {
	if exitqr.LooksLikeExitPayload(barcode) {
		return nil, domain.ErrReservedBarcode
	}
	if quantity <= 0 {
		quantity = 1
	}
	if int64(quantity) > int64(math.MaxInt32) {
		return nil, domain.ErrCartOverflow
	}

	product, err := s.productRepo.GetByBarcode(ctx, barcode)
	if err != nil {
		return nil, err
	}
	if !product.IsActive {
		return nil, domain.ErrProductInactive
	}

	return s.mutateCart(ctx, cartID, func(txCtx context.Context, summary *domain.CartSummary) error {
		var existingQty int64
		for _, it := range summary.Items {
			if it.Barcode == barcode {
				existingQty = int64(it.Quantity)
				break
			}
		}
		if err := validateCartOverflow(summary, barcode, product.Price, existingQty+int64(quantity)); err != nil {
			return err
		}
		return s.cartRepo.AddItem(txCtx, cartID, barcode, quantity)
	})
}

func (s *CartService) UpdateItemQuantity(ctx context.Context, cartID, barcode string, quantity int) (*domain.CartSummary, error) {
	if quantity > 0 && int64(quantity) > int64(math.MaxInt32) {
		return nil, domain.ErrCartOverflow
	}

	return s.mutateCart(ctx, cartID, func(txCtx context.Context, summary *domain.CartSummary) error {
		if quantity > 0 {
			if exitqr.LooksLikeExitPayload(barcode) {
				return domain.ErrReservedBarcode
			}
			var item *domain.CartItem
			for i, it := range summary.Items {
				if it.Barcode == barcode {
					item = &summary.Items[i]
					break
				}
			}
			if item == nil {
				return domain.ErrNotFound
			}
			if !item.IsActive {
				return domain.ErrProductInactive
			}
			// A catalog price increase can require several reductions before checkout fits.
			if quantity >= item.Quantity {
				if err := validateCartOverflow(summary, barcode, item.UnitPrice, int64(quantity)); err != nil {
					return err
				}
			}
		}
		return s.cartRepo.UpdateItemQuantity(txCtx, cartID, barcode, quantity)
	})
}

func (s *CartService) RemoveItem(ctx context.Context, cartID, barcode string) (*domain.CartSummary, error) {
	return s.mutateCart(ctx, cartID, func(txCtx context.Context, _ *domain.CartSummary) error {
		return s.cartRepo.RemoveItem(txCtx, cartID, barcode)
	})
}

func (s *CartService) AbandonCart(ctx context.Context, cartID string) error {
	return s.execInTx(ctx, func(txCtx context.Context) error {
		if _, err := s.ensureCartActiveSummary(txCtx, cartID); err != nil {
			return err
		}
		return s.cartRepo.MarkCartAbandoned(txCtx, cartID)
	})
}
