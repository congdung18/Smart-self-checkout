package postgres_test

import (
	"context"
	"errors"
	"math"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"smart-self-checkout/internal/adapter/vietqr"
	"smart-self-checkout/internal/domain"
	"smart-self-checkout/internal/service"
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
