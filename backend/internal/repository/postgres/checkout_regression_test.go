package postgres_test

import (
	"context"
	"errors"
	"math"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"smart-self-checkout/internal/adapter/vietqr"
	"smart-self-checkout/internal/domain"
	"smart-self-checkout/internal/repository/postgres"
	"smart-self-checkout/internal/service"
	"smart-self-checkout/pkg/exitqr"
)

func assertOpenCart(t *testing.T, e *testEnv, cart string) {
	t.Helper()
	var status string
	var orders int
	err := e.pool.QueryRow(context.Background(), "SELECT status, (SELECT count(*) FROM orders WHERE cart_id=$1) FROM carts WHERE id=$1", cart).Scan(&status, &orders)
	if err != nil || status != "ACTIVE" || orders != 0 {
		t.Fatalf("after failed checkout: cart=%s orders=%d err=%v", status, orders, err)
	}
}

func TestPostgres_ReservedExitBarcode(t *testing.T) {
	ctx := context.Background()
	e := newTestEnv(t, openTestPool(t))
	cart := e.createCartWithItem(e.insertProduct(10, 2, true), 1)
	reserved := exitqr.GenerateExitToken("ORD-1", time.Now(), e.exitSecret)
	ordinary := "EXIT|" + nextID("SKU")
	for _, code := range []string{reserved, ordinary} {
		if _, err := e.pool.Exec(ctx, "INSERT INTO products (barcode,name,price,stock) VALUES ($1,'Test',5,1)", code); err != nil {
			t.Fatal(err)
		}
		e.products = append(e.products, code)
	}
	exit := service.NewExitService(postgres.NewExitRepository(e.pool), e.txManager, service.ExitServiceConfig{})
	items, err := exit.Products(ctx)
	if err != nil || slices.ContainsFunc(items, func(p domain.ExitProduct) bool { return p.Barcode == reserved }) ||
		!slices.ContainsFunc(items, func(p domain.ExitProduct) bool { return p.Barcode == ordinary }) {
		t.Fatal("exit catalog must exclude only receipt-shaped codes")
	}
	req := httptest.NewRequest(http.MethodPost, "/api/v1/carts/"+cart+"/items", strings.NewReader(`{"barcode":" `+reserved+` "}`))
	rec := httptest.NewRecorder()
	e.router.ServeHTTP(rec, req)
	if rec.Code != http.StatusBadRequest || strings.Contains(rec.Body.String(), reserved) {
		t.Errorf("expected 400 without echoing QR, got %d", rec.Code)
	}
	summary, err := e.cartRepo.GetCartSummary(ctx, cart)
	if err != nil || len(summary.Items) != 1 {
		t.Fatal("reserved barcode modified cart")
	}
	// Simulate a cart created before the barcode reservation.
	if err := e.cartRepo.AddItem(ctx, cart, reserved, 1); err != nil {
		t.Fatal(err)
	}
	if _, err := e.cartSvc.UpdateItemQuantity(ctx, cart, reserved, 2); !errors.Is(err, domain.ErrReservedBarcode) {
		t.Fatal("reserved barcode quantity increased")
	}
	key := nextID("checkout")
	if _, err := e.orderSvc.Checkout(ctx, cart, key); !errors.Is(err, domain.ErrReservedBarcode) {
		t.Fatal("checkout accepted a barcode the exit scanner rejects")
	}
	assertOpenCart(t, e, cart)
	if _, err := e.cartSvc.RemoveItem(ctx, cart, reserved); err != nil {
		t.Fatal(err)
	}
	if _, err := e.cartSvc.AddItem(ctx, cart, ordinary, 1); err != nil {
		t.Fatal(err)
	}
	result, err := e.orderSvc.Checkout(ctx, cart, key)
	if err != nil {
		t.Fatal(err)
	}
	e.trackOrder(result.OrderID)
	if result.IsReplay || result.TotalAmount != 15 {
		t.Fatal("corrected cart did not check out normally")
	}
}

func TestPostgres_CheckoutVietQRFailure(t *testing.T) {
	ctx := context.Background()
	e := newTestEnv(t, openTestPool(t))
	code := e.insertProduct(10, 3, true)
	cart := e.createCartWithItem(code, 2)
	broken := service.NewOrderService(e.orderRepo, e.cartRepo, e.productRepo, vietqr.NewGenerator("", "", ""), e.txManager, e.exitSecret)
	key := nextID("checkout")
	if _, err := broken.Checkout(ctx, cart, key); err == nil {
		t.Fatal("expected VietQR generation to fail")
	}
	assertOpenCart(t, e, cart)
	malformed := service.NewOrderService(e.orderRepo, e.cartRepo, e.productRepo, vietqr.NewGenerator("970436", "12 34", ""), e.txManager, e.exitSecret)
	if _, err := malformed.Checkout(ctx, cart, key); err == nil {
		t.Fatal("malformed account accepted")
	}
	assertOpenCart(t, e, cart)
	if _, err := e.cartSvc.UpdateItemQuantity(ctx, cart, code, 1); err != nil {
		t.Fatal(err)
	}
	result, err := e.orderSvc.Checkout(ctx, cart, key)
	if err != nil {
		t.Fatal(err)
	}
	e.trackOrder(result.OrderID)
	if result.IsReplay || result.TotalAmount != 10 {
		t.Fatal("failed checkout consumed key or froze quantities")
	}
}

func TestPostgres_PatchRequiresQuantity(t *testing.T) {
	for _, body := range []string{"{}", `{"quantity":null}`, `{"other":1}`, `null`} {
		t.Run(body, func(t *testing.T) {
			e := newTestEnv(t, openTestPool(t))
			code := e.insertProduct(10, 3, true)
			cart := e.createCartWithItem(code, 2)
			req := httptest.NewRequest(http.MethodPatch, "/api/v1/carts/"+cart+"/items/"+code, strings.NewReader(body))
			rec := httptest.NewRecorder()
			e.router.ServeHTTP(rec, req)
			if rec.Code != http.StatusBadRequest {
				t.Errorf("expected 400, got %d", rec.Code)
			}
			summary, err := e.cartRepo.GetCartSummary(context.Background(), cart)
			if err != nil || len(summary.Items) != 1 || summary.Items[0].Quantity != 2 {
				t.Fatal("invalid PATCH modified the cart")
			}
		})
	}
}

func TestPostgres_CheckoutPriceDrift(t *testing.T) {
	for _, scenario := range []string{"reduce", "remove", "multiple_lines", "exact_limit"} {
		t.Run(scenario, func(t *testing.T) {
			ctx := context.Background()
			e := newTestEnv(t, openTestPool(t))
			code := e.insertProduct(1, 500, true)
			cart := e.createCartWithItem(code, 500)
			price := 5000000
			if scenario == "multiple_lines" || scenario == "exact_limit" {
				price = 4000000
				otherPrice := math.MaxInt32 - 500*price
				if scenario == "multiple_lines" {
					otherPrice++
				}
				other := e.insertProduct(otherPrice, 1, true)
				if _, err := e.cartSvc.AddItem(ctx, cart, other, 1); err != nil {
					t.Fatal(err)
				}
			}
			if _, err := e.pool.Exec(ctx, "UPDATE products SET price=$1 WHERE barcode=$2", price, code); err != nil {
				t.Fatal(err)
			}
			key := nextID("checkout")
			result, err := e.orderSvc.Checkout(ctx, cart, key)
			if scenario == "exact_limit" {
				if err != nil || result.TotalAmount != math.MaxInt32 {
					t.Fatalf("valid INT boundary rejected: %v", err)
				}
				e.trackOrder(result.OrderID)
				return
			}
			if !errors.Is(err, domain.ErrCartOverflow) {
				t.Errorf("expected cart overflow, got %v", err)
			}
			assertOpenCart(t, e, cart)
			if scenario == "reduce" {
				// A single decrement still leaves the cart above the order column's limit.
				smaller, err := e.cartSvc.UpdateItemQuantity(ctx, cart, code, 499)
				if err != nil || smaller.TotalAmount != 499*price {
					t.Fatalf("cannot reduce oversized cart incrementally: %v", err)
				}
				rec := requestExit(e.router, "/api/v1/orders/checkout", key, map[string]string{"cart_id": cart})
				if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), domain.ErrCartOverflow.Error()) {
					t.Fatalf("expected checkout overflow, got %d %s", rec.Code, rec.Body)
				}
				assertOpenCart(t, e, cart)
			}
			if scenario == "remove" {
				summary, err := e.cartSvc.RemoveItem(ctx, cart, code)
				if err != nil || len(summary.Items) != 0 {
					t.Fatalf("cannot remove oversized line: %v", err)
				}
				return
			}
			if _, err := e.cartSvc.UpdateItemQuantity(ctx, cart, code, 1); err != nil {
				t.Fatal(err)
			}
			result, err = e.orderSvc.Checkout(ctx, cart, key)
			if err != nil {
				t.Fatal(err)
			}
			e.trackOrder(result.OrderID)
		})
	}
}
