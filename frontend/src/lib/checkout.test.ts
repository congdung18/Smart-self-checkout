import { expect, jest, test } from '@jest/globals';
import { acceptScan, cartFrom, config, orderFrom, request, statusFrom } from './checkout';

test.each(['Failed to fetch', 'Network request failed'])(
  'shows a Vietnamese connection message for %s',
  async (message) => {
    const api = jest.replaceProperty(config, 'api', 'https://example.invalid');
    const fetchSpy = jest.spyOn(globalThis, 'fetch').mockRejectedValueOnce(new TypeError(message));
    try {
      await expect(request('/orders/checkout', 'POST')).rejects.toThrow(
        'Mất kết nối đến máy chủ. Vui lòng kiểm tra mạng và thử lại.',
      );
    } finally {
      fetchSpy.mockRestore();
      api.restore();
    }
  },
);

test('debounces repeated camera frames and accepts a different product immediately', () => {
  const previous = { code: '893', time: 1000 };
  expect(acceptScan(previous, '893', 1499)).toBe(false);
  expect(acceptScan(previous, '893', 1500)).toBe(true);
  expect(acceptScan(previous, '894', 1001)).toBe(true);
});
test('preserves server totals and rejects invalid quantities', () => {
  const cart = {
    cart_id: 'cart',
    items: [{ barcode: '001', name: 'Sữa', quantity: 2, price: 10000 }],
    total_amount: 19000,
  };
  expect(cartFrom(cart)).toEqual(cart);
  expect(() =>
    cartFrom({ ...cart, items: [{ ...cart.items[0], quantity: -1 }] }),
  ).toThrow();
});
test('requires a receipt for a paid order and a valid expiry for checkout', () => {
  expect(() => statusFrom({ status: 'PAID' })).toThrow();
  expect(() =>
    statusFrom(
      {
        order_id: 'other',
        status: 'PAID',
        receipt: { exit_qr_payload: 'receipt' },
      },
      'order',
    ),
  ).toThrow();
  expect(statusFrom({ status: 'EXPIRED' })).toEqual({ status: 'EXPIRED' });
  expect(() =>
    orderFrom({ order_id: 'order', expires_at: 'invalid', vietqr: {} }),
  ).toThrow();
});
