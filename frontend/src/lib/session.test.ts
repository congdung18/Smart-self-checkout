import { beforeEach, expect, jest, test } from '@jest/globals';
import AsyncStorage from '@react-native-async-storage/async-storage';
import { ApiError, config, request } from './checkout';
import {
  abandon,
  checkout,
  edit,
  finish,
  refresh,
  restore,
  run,
  start,
  updatePayment,
  useShop,
} from './session';

jest.mock('@react-native-async-storage/async-storage', () =>
  jest.requireActual(
    '@react-native-async-storage/async-storage/jest/async-storage-mock',
  ),
);
jest.mock('expo', () => ({
  uuid: {
    v4: () =>
      jest
        .requireActual<{ randomUUID: () => string }>('node:crypto')
        .randomUUID(),
  },
}));
jest.mock('./checkout', () => ({
  ...jest.requireActual<typeof import('./checkout')>('./checkout'),
  request: jest.fn(),
}));

const api = jest.mocked(request);
const empty = { cart_id: 'cart', total_amount: 0, items: [] };
const cart = {
  ...empty,
  total_amount: 10000,
  items: [
    {
      barcode: '001',
      name: 'Sữa',
      unit_price: 5000,
      subtotal: 10000,
      quantity: 2,
    },
  ],
};
const order = {
  order_id: 'order',
  status: 'PENDING',
  expires_at: new Date().toISOString(),
  total_amount: 10000,
  vietqr: { qr_url: 'https://example.invalid/qr', deep_link: 'bank://pay' },
};
beforeEach(async () => {
  await AsyncStorage.clear();
  api.mockReset();
  config.api = 'https://example.invalid/api/v1';
  config.store = 'store';
  useShop.setState({ ready: false, session: null, busy: false, error: '' });
  api.mockResolvedValueOnce(empty);
  await restore();
});
test('scan, retry checkout with same key after restart, then display paid receipt', async () => {
  api.mockResolvedValueOnce(cart);
  await edit('001');
  expect(api).toHaveBeenLastCalledWith('/carts/cart/items', 'POST', {
    barcode: '001',
    quantity: 1,
  });
  api.mockRejectedValueOnce(Error('offline'));
  await run(checkout);
  const key = useShop.getState().session?.key;
  expect(key).toBeTruthy();
  useShop.setState({ session: null });
  await restore();
  api
    .mockResolvedValueOnce({ ...order, status: 'PAID' })
    .mockResolvedValueOnce({
      order_id: order.order_id,
      status: 'PAID',
      receipt: { exit_qr_payload: 'receipt' },
    });
  await checkout();
  expect(api).toHaveBeenCalledWith(
    '/orders/checkout',
    'POST',
    { cart_id: 'cart' },
    key,
  );
  expect(api).toHaveBeenLastCalledWith('/orders/order/status');
  expect(useShop.getState().session?.payment?.status).toBe('PAID');
  await finish();
  expect(useShop.getState().session).toBeNull();
});
test('expiry rebuilds a fresh cart with the server totals and preserves quantities', async () => {
  const replacement = { ...empty, cart_id: 'fresh' };
  const repriced = {
    ...cart,
    cart_id: replacement.cart_id,
    total_amount: 12000,
    items: [{ ...cart.items[0], unit_price: 6000, subtotal: 12000 }],
  };
  api
    .mockResolvedValueOnce(cart)
    .mockResolvedValueOnce(order)
    .mockResolvedValueOnce({ order_id: order.order_id, status: 'EXPIRED' })
    .mockResolvedValueOnce(replacement)
    .mockResolvedValueOnce(repriced);
  await edit('001');
  await checkout();
  await refresh();
  await finish();
  expect(api).toHaveBeenLastCalledWith('/carts/fresh/items', 'POST', {
    barcode: '001',
    quantity: 2,
  });
  expect(useShop.getState().session?.cart.total_amount).toBe(12000);
  api.mockResolvedValueOnce({ ...order, order_id: 'next' });
  await checkout();
  expect(api).toHaveBeenLastCalledWith(
    '/orders/checkout',
    'POST',
    { cart_id: 'fresh' },
    expect.any(String),
  );
});
test('failed cart recovery keeps the expired session available to retry', async () => {
  api
    .mockResolvedValueOnce(cart)
    .mockResolvedValueOnce({ ...order, status: 'EXPIRED' });
  await edit('001');
  await checkout();
  const expiredSession = useShop.getState().session;
  api
    .mockResolvedValueOnce({ ...empty, cart_id: 'fresh' })
    .mockRejectedValueOnce(new ApiError(404, 'product not found'))
    .mockResolvedValueOnce({ status: 'ABANDONED' });
  await expect(finish()).rejects.toThrow('product not found');
  expect(useShop.getState().session).toEqual(expiredSession);
  expect(api).toHaveBeenLastCalledWith('/carts/fresh', 'DELETE');
});
test('cancel reconciles with the backend when a concurrent payment wins', async () => {
  api.mockResolvedValueOnce(cart).mockResolvedValueOnce(order);
  await edit('001');
  await checkout();
  api.mockRejectedValueOnce(new ApiError(409)).mockResolvedValueOnce({
    order_id: order.order_id,
    status: 'PAID',
    receipt: { exit_qr_payload: 'receipt' },
  });
  await updatePayment('cancel');
  expect(api).toHaveBeenLastCalledWith('/orders/order/status');
  expect(useShop.getState().session?.payment?.status).toBe('PAID');
});
test('uses the backend default store when the app has no store override', async () => {
  config.store = undefined;
  api.mockResolvedValueOnce(empty);
  await start();
  expect(api).toHaveBeenLastCalledWith('/carts', 'POST', {});
});
test('unknown barcode preserves the cart, updates use PATCH, zero uses DELETE', async () => {
  api.mockRejectedValueOnce(new ApiError(404, 'product not found'));
  await run(() => edit('missing'));
  expect(useShop.getState().error).toMatch('Không tìm thấy');
  expect(useShop.getState().session?.cart).toEqual(empty);
  api.mockResolvedValueOnce(cart);
  await edit('001', 2);
  expect(api).toHaveBeenLastCalledWith('/carts/cart/items/001', 'PATCH', {
    quantity: 2,
  });
  api.mockResolvedValueOnce(empty);
  await edit('001', 0);
  expect(api).toHaveBeenLastCalledWith(
    '/carts/cart/items/001',
    'DELETE',
    undefined,
  );
  api.mockResolvedValueOnce({ status: 'ABANDONED' });
  await abandon();
  expect(useShop.getState().session).toBeNull();
});
