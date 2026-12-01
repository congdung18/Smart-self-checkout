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
  useShop,
} from './session';

jest.mock('@react-native-async-storage/async-storage', () =>
  jest.requireActual(
    '@react-native-async-storage/async-storage/jest/async-storage-mock',
  ),
);
jest.mock('expo', () => ({
  uuid: { v4: () =>
    jest
      .requireActual<{ randomUUID: () => string }>('node:crypto')
      .randomUUID() },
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
  items: [{ barcode: '001', name: 'Sữa', price: 10000, quantity: 1 }],
};
const order = {
  order_id: 'order',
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
  api.mockResolvedValueOnce(order);
  await checkout();
  expect(api).toHaveBeenLastCalledWith(
    '/orders/checkout',
    'POST',
    { cart_id: 'cart' },
    key,
  );
  api.mockResolvedValueOnce({
    status: 'PAID',
    receipt: { exit_qr_payload: 'receipt' },
  });
  await refresh();
  expect(useShop.getState().session?.payment?.status).toBe('PAID');
  await finish();
  expect(useShop.getState().session).toBeNull();
});
test('expiry restores the cart for a new checkout attempt', async () => {
  api
    .mockResolvedValueOnce(cart)
    .mockResolvedValueOnce(order)
    .mockResolvedValueOnce({ status: 'EXPIRED' });
  await edit('001');
  await checkout();
  await refresh();
  await finish();
  expect(useShop.getState().session).toEqual({ cart });
});
test('unknown barcode preserves the cart, updates use PATCH, zero uses DELETE', async () => {
  api.mockRejectedValueOnce(new ApiError(404));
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
