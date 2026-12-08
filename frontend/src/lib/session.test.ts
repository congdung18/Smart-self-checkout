import { beforeEach, expect, jest, test } from '@jest/globals';
import AsyncStorage from '@react-native-async-storage/async-storage';
import { Platform } from 'react-native';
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
  expect(useShop.getState().session?.cart?.total_amount).toBe(12000);
  api.mockResolvedValueOnce({ ...order, order_id: 'next' });
  await checkout();
  expect(api).toHaveBeenLastCalledWith(
    '/orders/checkout',
    'POST',
    { cart_id: 'fresh' },
    expect.any(String),
  );
});
test('a confirmed missing cart offers a new cart and clears the lost checkout key', async () => {
  api.mockResolvedValueOnce(cart).mockRejectedValueOnce(new ApiError(404, 'cart not found'));
  await edit('001');
  await run(checkout);
  expect(useShop.getState()).toMatchObject({ session: null, recovery: 'missing-cart' });
  expect(await AsyncStorage.getAllKeys()).toHaveLength(0);

  api.mockResolvedValueOnce({ ...empty, cart_id: 'new-cart' });
  await run(start);
  expect(useShop.getState()).toMatchObject({
    session: { cart: { cart_id: 'new-cart' } },
    recovery: null,
  });
});

test('keeps a corrupt cache until the shopper chooses to start a new cart', async () => {
  const [storageKey] = await AsyncStorage.getAllKeys();
  await AsyncStorage.setItem(storageKey, '{');
  useShop.setState({ session: null, ready: false });

  await run(restore);
  expect(useShop.getState()).toMatchObject({ session: null, ready: true, recovery: 'invalid-session' });
  expect(await AsyncStorage.getItem(storageKey)).toBe('{');
  expect(api).toHaveBeenCalledTimes(1);

  api.mockResolvedValueOnce({ ...empty, cart_id: 'new-cart' });
  await run(start);
  expect(useShop.getState().session?.cart?.cart_id).toBe('new-cart');
});

test('recovers an exit receipt from an order ID when checkout details are damaged', async () => {
  const [storageKey] = await AsyncStorage.getAllKeys();
  await AsyncStorage.setItem(storageKey, JSON.stringify({ order: { order_id: order.order_id, vietqr: false } }));
  api.mockResolvedValueOnce({
    order_id: order.order_id,
    status: 'PAID',
    receipt: { exit_qr_payload: 'receipt' },
  });

  await run(restore);
  expect(api).toHaveBeenLastCalledWith('/orders/order/status');
  expect(useShop.getState().session).toMatchObject({ cart: null, order: { order_id: order.order_id },
    payment: { status: 'PAID', receipt: { exit_qr_payload: 'receipt' } } });
  await run(restore);
  expect(api).toHaveBeenCalledTimes(2);
});

test('replays checkout with the saved key when only the cart ID survives', async () => {
  const [storageKey] = await AsyncStorage.getAllKeys();
  await AsyncStorage.setItem(storageKey, JSON.stringify({ cart: { cart_id: cart.cart_id }, key: 'original-key' }));
  api.mockResolvedValueOnce(order);

  await run(restore);
  expect(api).toHaveBeenLastCalledWith('/orders/checkout', 'POST', { cart_id: cart.cart_id }, 'original-key');
  expect(useShop.getState().session).toMatchObject({ cart: null, payment: { status: 'PENDING' } });
});

test('retries a temporary storage read error with the original cached session', async () => {
  jest.mocked(AsyncStorage.getItem).mockRejectedValueOnce(new Error('storage unavailable'));
  useShop.setState({ session: null, ready: false });
  await run(restore);
  expect(useShop.getState()).toMatchObject({ ready: false, error: 'storage unavailable' });
  await run(restore);
  expect(useShop.getState()).toMatchObject({ ready: true, session: { cart: empty }, error: '' });
});

test('a stale tab adopts the other tab’s order under the Web Lock instead of checking out again', async () => {
  api.mockResolvedValueOnce(cart);
  await edit('001');
  const [storageKey] = await AsyncStorage.getAllKeys();
  const requestLock = jest.fn(async (_key: string, work: () => Promise<void>) => {
    await AsyncStorage.setItem(storageKey, JSON.stringify({
      cart, key: 'winning-key', order, payment: { status: 'PENDING' },
    }));
    await work();
  });
  const originalLocks = Object.getOwnPropertyDescriptor(window.navigator, 'locks');
  const platform = jest.replaceProperty(Platform, 'OS', 'web');
  Object.defineProperty(window.navigator, 'locks', {
    configurable: true, value: { request: requestLock },
  });
  try {
    await run(checkout);
    expect(requestLock).toHaveBeenCalledWith(storageKey, expect.any(Function));
    expect(api).toHaveBeenCalledTimes(2);
    expect(useShop.getState().session).toMatchObject({ key: 'winning-key', order: { order_id: order.order_id } });
  } finally {
    platform.restore();
    if (originalLocks) Object.defineProperty(window.navigator, 'locks', originalLocks);
    else Reflect.deleteProperty(window.navigator, 'locks');
  }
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
async function openPendingOrder() {
  api.mockResolvedValueOnce(cart).mockResolvedValueOnce(order);
  await edit('001');
  await checkout();
}

test('cancel reconciles with the backend when a concurrent payment wins', async () => {
  await openPendingOrder();
  api.mockRejectedValueOnce(new ApiError(409)).mockResolvedValueOnce({
    order_id: order.order_id,
    status: 'PAID',
    receipt: { exit_qr_payload: 'receipt' },
  });
  await run(() => updatePayment('cancel'));
  expect(api).toHaveBeenLastCalledWith('/orders/order/status');
  expect(useShop.getState().session?.payment?.status).toBe('PAID');
});

test('a GET already in flight allows cancellation and its late response is ignored', async () => {
  await openPendingOrder();
  let resolveStatus!: (value: unknown) => void;
  api
    .mockImplementationOnce(
      () => new Promise((resolve) => { resolveStatus = resolve; }),
    )
    .mockRejectedValueOnce(new ApiError(503, 'cancel unavailable'));

  const poll = refresh();
  expect(api).toHaveBeenLastCalledWith('/orders/order/status');
  expect(useShop.getState().busy).toBe(false);
  await refresh();
  expect(api.mock.calls.filter(([path]) => path === '/orders/order/status'))
    .toHaveLength(1);

  await run(() => updatePayment('cancel'));
  expect(api).toHaveBeenLastCalledWith('/orders/order/cancel', 'POST', undefined);
  expect(useShop.getState()).toMatchObject({
    busy: false,
    error: 'cancel unavailable',
  });
  resolveStatus({ order_id: order.order_id, status: 'EXPIRED' });
  await poll;
  expect(useShop.getState().session?.payment?.status).toBe('PENDING');
});

test('polling waits for a pending POST and preserves its error when polling resumes', async () => {
  await openPendingOrder();
  let rejectCancel!: (error: Error) => void;
  api.mockImplementationOnce(
    () => new Promise((_resolve, reject) => { rejectCancel = reject; }),
  );

  const cancel = run(() => updatePayment('cancel'));
  await refresh();
  expect(api).toHaveBeenLastCalledWith('/orders/order/cancel', 'POST', undefined);
  rejectCancel(new ApiError(503, 'cancel unavailable'));
  await cancel;

  api.mockRejectedValueOnce(new Error('offline')).mockResolvedValueOnce({
    order_id: order.order_id,
    status: 'PENDING',
  });
  await refresh();
  expect(useShop.getState()).toMatchObject({
    error: 'cancel unavailable',
    pollError: 'offline',
  });
  await refresh();
  expect(api).toHaveBeenLastCalledWith('/orders/order/status');
  expect(useShop.getState()).toMatchObject({
    error: 'cancel unavailable',
    pollError: '',
  });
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
