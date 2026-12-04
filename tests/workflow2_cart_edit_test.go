package tests_test

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestW2_01_PatchUpdateItemQuantity(t *testing.T) {
	env := newContractEnv(t)
	cart := env.createCart(t)
	env.addItem(t, cart.CartID, "89345601", 1)

	// Increase quantity to 4
	resp, raw := env.doJSON(t, http.MethodPatch, "/carts/"+cart.CartID+"/items/89345601", UpdateQtyRequest{Quantity: 4}, nil)
	require.Equal(t, http.StatusOK, resp.StatusCode, "body: %s", string(raw))

	var updated CartResponse
	require.NoError(t, json.Unmarshal(raw, &updated))
	require.Len(t, updated.Items, 1)
	assert.Equal(t, 4, updated.Items[0].Quantity)
	assert.Equal(t, 40000, updated.Items[0].Subtotal)
	assert.Equal(t, 40000, updated.TotalAmount)

	// Decrease quantity back to 1
	resp2, raw2 := env.doJSON(t, http.MethodPatch, "/carts/"+cart.CartID+"/items/89345601", UpdateQtyRequest{Quantity: 1}, nil)
	require.Equal(t, http.StatusOK, resp2.StatusCode, "body: %s", string(raw2))

	var decreased CartResponse
	require.NoError(t, json.Unmarshal(raw2, &decreased))
	require.Len(t, decreased.Items, 1)
	assert.Equal(t, 1, decreased.Items[0].Quantity)
	assert.Equal(t, 10000, decreased.TotalAmount)
}

func TestW2_02_PatchNonPositiveAutoRemovesItem(t *testing.T) {
	env := newContractEnv(t)

	for _, tc := range []struct {
		name string
		qty  int
	}{
		{name: "quantity zero auto-removes item", qty: 0},
		{name: "negative quantity auto-removes item", qty: -1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cart := env.createCart(t)
			env.addItem(t, cart.CartID, "89345601", 2)

			resp, raw := env.doJSON(t, http.MethodPatch, "/carts/"+cart.CartID+"/items/89345601", UpdateQtyRequest{Quantity: tc.qty}, nil)
			require.Equal(t, http.StatusOK, resp.StatusCode, "body: %s", string(raw))

			var updated CartResponse
			require.NoError(t, json.Unmarshal(raw, &updated))
			assert.Empty(t, updated.Items)
			assert.Equal(t, 0, updated.TotalAmount)
		})
	}
}

func TestW2_03_DeleteSingleItem(t *testing.T) {
	env := newContractEnv(t)
	cart := env.createCart(t)
	env.addItem(t, cart.CartID, "89345601", 1) // 10,000
	env.addItem(t, cart.CartID, "89345602", 2) // 10,000

	resp, raw := env.doJSON(t, http.MethodDelete, "/carts/"+cart.CartID+"/items/89345602", nil, nil)
	require.Equal(t, http.StatusOK, resp.StatusCode, "body: %s", string(raw))

	var updated CartResponse
	require.NoError(t, json.Unmarshal(raw, &updated))
	require.Len(t, updated.Items, 1)
	assert.Equal(t, "89345601", updated.Items[0].Barcode)
	assert.Equal(t, 10000, updated.TotalAmount)
}

func TestW2_04_DeleteLastItemResetsTotalToZero(t *testing.T) {
	env := newContractEnv(t)
	cart := env.createCart(t)
	env.addItem(t, cart.CartID, "89345603", 2)

	resp, raw := env.doJSON(t, http.MethodDelete, "/carts/"+cart.CartID+"/items/89345603", nil, nil)
	require.Equal(t, http.StatusOK, resp.StatusCode, "body: %s", string(raw))

	var updated CartResponse
	require.NoError(t, json.Unmarshal(raw, &updated))
	assert.Empty(t, updated.Items)
	assert.Equal(t, 0, updated.TotalAmount)
}

func TestW2_05_AbandonCartBlocksCheckout(t *testing.T) {
	env := newContractEnv(t)
	cart := env.createCart(t)
	env.addItem(t, cart.CartID, "89345601", 1)

	resp, raw := env.doJSON(t, http.MethodDelete, "/carts/"+cart.CartID, nil, nil)
	require.Equal(t, http.StatusOK, resp.StatusCode, "body: %s", string(raw))

	var abandonResp map[string]string
	require.NoError(t, json.Unmarshal(raw, &abandonResp))
	assert.Equal(t, "ABANDONED", abandonResp["status"])

	chkResp, chkRaw, _ := env.checkout(t, cart.CartID, randomID(t, "idemp"))
	require.Equal(t, http.StatusBadRequest, chkResp.StatusCode, "body: %s", string(chkRaw))
}
