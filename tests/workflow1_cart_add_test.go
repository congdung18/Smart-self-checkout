package tests_test

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestW1_01_CreateCartSession(t *testing.T) {
	env := newContractEnv(t)

	resp, raw := env.doJSON(t, http.MethodPost, "/carts", CreateCartRequest{StoreID: testStoreID}, nil)
	require.Equal(t, http.StatusCreated, resp.StatusCode, "body: %s", string(raw))

	var cart CartResponse
	require.NoError(t, json.Unmarshal(raw, &cart))
	require.NotEmpty(t, cart.CartID)
	assert.Equal(t, testStoreID, cart.StoreID)
	assert.Equal(t, "ACTIVE", cart.Status)
	assert.Empty(t, cart.Items)
	assert.Equal(t, 0, cart.TotalAmount)

	if env.DB != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		var status string
		err := env.DB.QueryRow(ctx, `SELECT status FROM carts WHERE id = $1`, cart.CartID).Scan(&status)
		require.NoError(t, err)
		require.Equal(t, "ACTIVE", status)
	}
}

func TestW1_02_ScanSingleSeededProduct(t *testing.T) {
	env := newContractEnv(t)
	cart := env.createCart(t)

	updated := env.addItem(t, cart.CartID, "89345601", 1)
	require.Len(t, updated.Items, 1)
	assert.Equal(t, "89345601", updated.Items[0].Barcode)
	assert.Equal(t, "Coca-Cola Can 330ml", updated.Items[0].Name)
	assert.Equal(t, 10000, updated.Items[0].UnitPrice)
	assert.Equal(t, 1, updated.Items[0].Quantity)
	assert.Equal(t, 10000, updated.Items[0].Subtotal)
	assert.Equal(t, 10000, updated.TotalAmount)
}

func TestW1_03_ScanMultipleDistinctItems(t *testing.T) {
	env := newContractEnv(t)
	cart := env.createCart(t)

	env.addItem(t, cart.CartID, "89345601", 2)              // 2 * 10,000 = 20,000
	env.addItem(t, cart.CartID, "89345602", 1)              // 1 * 5,000  =  5,000
	finalCart := env.addItem(t, cart.CartID, "89345605", 2) // 2 * 4,500  =  9,000

	require.Len(t, finalCart.Items, 3)
	assert.Equal(t, 34000, finalCart.TotalAmount)
}

func TestW1_04_DuplicateBarcodeScanUpsert(t *testing.T) {
	env := newContractEnv(t)
	cart := env.createCart(t)

	env.addItem(t, cart.CartID, "89345603", 1)
	updated := env.addItem(t, cart.CartID, "89345603", 2)

	require.Len(t, updated.Items, 1, "duplicate barcode must upsert instead of inserting a second row")
	assert.Equal(t, "89345603", updated.Items[0].Barcode)
	assert.Equal(t, 3, updated.Items[0].Quantity)
	assert.Equal(t, 21000, updated.Items[0].Subtotal)
	assert.Equal(t, 21000, updated.TotalAmount)
}

func TestW1_05_NonPositiveQuantityFallback(t *testing.T) {
	env := newContractEnv(t)

	t.Run("quantity zero defaults to 1", func(t *testing.T) {
		cart := env.createCart(t)
		updated := env.addItem(t, cart.CartID, "89345601", 0)
		require.Len(t, updated.Items, 1)
		assert.Equal(t, 1, updated.Items[0].Quantity)
		assert.Equal(t, 10000, updated.TotalAmount)
	})

	t.Run("negative quantity defaults to 1", func(t *testing.T) {
		cart := env.createCart(t)
		updated := env.addItem(t, cart.CartID, "89345601", -3)
		require.Len(t, updated.Items, 1)
		assert.Equal(t, 1, updated.Items[0].Quantity)
		assert.Equal(t, 10000, updated.TotalAmount)
	})
}

func TestW1_06_Rule2_ServerAuthoritativePricing(t *testing.T) {
	env := newContractEnv(t)
	cart := env.createCart(t)

	// Send forged price fields alongside barcode & quantity; server must ignore client prices.
	tamperedPayload := map[string]any{
		"barcode":    "89345601",
		"quantity":   2,
		"price":      1,
		"unit_price": 1,
		"subtotal":   2,
	}
	resp, raw := env.doJSON(t, http.MethodPost, "/carts/"+cart.CartID+"/items", tamperedPayload, nil)
	require.Equal(t, http.StatusOK, resp.StatusCode, "body: %s", string(raw))

	var updated CartResponse
	require.NoError(t, json.Unmarshal(raw, &updated))
	require.Len(t, updated.Items, 1)
	assert.Equal(t, 10000, updated.Items[0].UnitPrice)
	assert.Equal(t, 20000, updated.Items[0].Subtotal)
	assert.Equal(t, 20000, updated.TotalAmount)
}

func TestW1_07_UnknownBarcodeReturns404(t *testing.T) {
	env := newContractEnv(t)
	cart := env.createCart(t)
	env.addItem(t, cart.CartID, "89345602", 1)

	resp, raw := env.doJSON(t, http.MethodPost, "/carts/"+cart.CartID+"/items", AddItemRequest{
		Barcode:  "00000000",
		Quantity: 1,
	}, nil)
	require.Equal(t, http.StatusNotFound, resp.StatusCode, "body: %s", string(raw))

	var errResp ErrorResponse
	require.NoError(t, json.Unmarshal(raw, &errResp))
	assert.Contains(t, errResp.Error, "product not found")
}

func TestW1_08_InactiveProductReturns400(t *testing.T) {
	env := newLiveEnv(t)

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_, err := env.DB.Exec(ctx, `UPDATE products SET is_active = FALSE WHERE barcode = '89345604'`)
	require.NoError(t, err)

	cart := env.createCart(t)
	resp, raw := env.doJSON(t, http.MethodPost, "/carts/"+cart.CartID+"/items", AddItemRequest{
		Barcode:  "89345604",
		Quantity: 1,
	}, nil)
	require.Equal(t, http.StatusBadRequest, resp.StatusCode, "body: %s", string(raw))

	var errResp ErrorResponse
	require.NoError(t, json.Unmarshal(raw, &errResp))
	assert.Contains(t, errResp.Error, "product is inactive")
}
