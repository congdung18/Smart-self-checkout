import AsyncStorage from '@react-native-async-storage/async-storage';
import { uuid } from 'expo';
import { Platform } from 'react-native';
import { create } from 'zustand';
import {
  ApiError,
  barcodeMaxLength,
  cartFrom,
  config,
  orderFrom,
  record,
  request,
  statusFrom,
  type Cart,
  type Order,
  type Status,
} from './checkout';

type Session = {
  cart: Cart | null;
  key?: string;
  order?: Order | Pick<Order, 'order_id'>;
  payment?: Status;
};
type PaymentPoll = { stale: boolean; save?: Promise<void> };
let activePoll: PaymentPoll | undefined;
let persistedSession: string | null | undefined;
const storageKey = JSON.stringify(['ssc-v1', config.api, config.store]);
export const useShop = create<{
  session: Session | null;
  ready: boolean;
  busy: boolean;
  error: string;
  pollError: string;
  recovery: 'missing-cart' | 'invalid-session' | null;
}>(() => ({
  session: null,
  ready: false,
  busy: false,
  error: '',
  pollError: '',
  recovery: null,
}));

async function save(session: Session | null) {
  const saved = session ? JSON.stringify(session) : null;
  if (saved === null) await AsyncStorage.removeItem(storageKey);
  else await AsyncStorage.setItem(storageKey, saved);
  persistedSession = saved;
  useShop.setState({ session, ready: true, pollError: '', recovery: null });
}
function errorMessage(error: unknown) {
  return error instanceof Error
    ? error.message
    : 'Không thể kết nối. Vui lòng thử lại.';
}
export async function run(action: () => Promise<void>) {
  if (useShop.getState().busy) return;
  const snapshot = persistedSession;
  useShop.setState({ busy: true, error: '' });
  try {
    const locks = browserLocks();
    if (locks) {
      await locks.request(storageKey, async () => {
        if (
          action !== restore &&
          ((await syncSharedSession()) || snapshot !== persistedSession)
        )
          return;
        await action();
      });
    } else {
      await action();
    }
  } catch (error) {
    useShop.setState({ error: errorMessage(error) });
  } finally {
    useShop.setState({ busy: false });
  }
}

function browserLocks() {
  return Platform.OS === 'web' && typeof window !== 'undefined'
    ? window.navigator?.locks
    : undefined;
}

export function watchSession() {
  const locks = browserLocks();
  if (!locks) return;
  const onStorage = (event: StorageEvent) => {
    if (event.key !== storageKey && event.key !== null) return;
    void locks.request(storageKey, syncSharedSession).catch((error) => {
      useShop.setState((state) => ({ error: state.error || errorMessage(error) }));
    });
  };
  window.addEventListener('storage', onStorage);
  return () => window.removeEventListener('storage', onStorage);
}

async function syncSharedSession() {
  if (persistedSession === undefined) return false;
  const saved = await AsyncStorage.getItem(storageKey);
  if (saved === persistedSession) return false;
  persistedSession = saved;
  if (saved === null) {
    useShop.setState({ session: null, ready: true, pollError: '', recovery: null });
  } else {
    await restoreCached(saved);
  }
  return true;
}
function current() {
  const session = useShop.getState().session;
  if (!session) throw Error('Chưa mở giỏ hàng.');
  return session;
}
async function createCart() {
  return cartFrom(
    await request(
      '/carts',
      'POST',
      config.store ? { store_id: config.store } : {},
    ),
  );
}
export async function start() {
  await save({ cart: await createCart() });
}

function parseCached<T>(parse: () => T): T | undefined {
  try {
    return parse();
  } catch {
    return undefined;
  }
}

function savedId(value: unknown) {
  return typeof value === 'string' && value.trim() ? value : undefined;
}

function isMissingCart(error: unknown) {
  return error instanceof ApiError && error.status === 404 && error.detail === 'cart not found';
}

export async function restore() {
  const saved = await AsyncStorage.getItem(storageKey);
  persistedSession = saved;
  if (saved === null) {
    await start();
    return;
  }
  await restoreCached(saved);
}

async function restoreCached(saved: string) {
  const data = parseCached(() => record(JSON.parse(saved)));
  if (data) {
    const cart = parseCached(() => cartFrom(data.cart));
    const cartId = savedId(parseCached(() => record(data.cart))?.cart_id);
    const savedOrder = parseCached(() => record(data.order));
    const orderId = savedId(savedOrder?.order_id);
    const order = parseCached(() => orderFrom(savedOrder));
    const key = savedId(data.key);
    const payment = parseCached(() => statusFrom(data.payment));
    const orderReference = order ?? (orderId ? { order_id: orderId } : undefined);
    const hasSavedPayment =
      orderReference && payment && (cart || data.cart === null) &&
      (order || Object.keys(savedOrder ?? {}).length === 1);
    const hasSavedCart =
      cart && data.order === undefined && data.payment === undefined &&
      (key || data.key === undefined);

    if (hasSavedPayment || hasSavedCart) {
      useShop.setState({
        session: { cart: cart ?? null, key, order: orderReference, payment },
        ready: true,
        pollError: '',
        recovery: null,
      });
      return;
    }
    if (orderReference || (cartId && key)) {
      useShop.setState({ session: null, ready: false, recovery: null, pollError: '' });
    }
    if (orderReference) {
      try {
        const status = await fetchStatus(orderReference.order_id);
        await save({ cart: cart ?? null, key, order: orderReference, payment: status });
        return;
      } catch (error) {
        if (!(error instanceof ApiError && error.status === 404 && error.detail === 'order not found'))
          throw error;
      }
    }
    if (!orderReference && cartId && key) {
      try {
        const response = await requestCheckout(cartId, key);
        const result = await checkoutResult(response);
        await save({ cart: cart ?? null, key, ...result });
        return;
      } catch (error) {
        if (!isMissingCart(error)) throw error;
      }
    }
  }
  useShop.setState({ session: null, ready: true, pollError: '', recovery: 'invalid-session' });
}
const cartPath = (id: string) => '/carts/' + encodeURIComponent(id);
const orderPath = (id: string) => '/orders/' + encodeURIComponent(id);

async function addItem(cartId: string, barcode: string, quantity: number) {
  return cartFrom(
    await request(cartPath(cartId) + '/items', 'POST', { barcode, quantity }),
  );
}

export async function edit(code: string, quantity?: number) {
  const s = current();
  if (s.key || s.order) throw Error('Giỏ hàng đang thanh toán.');
  if (!s.cart) throw Error('Chưa mở giỏ hàng.');
  const path = cartPath(s.cart.cart_id) + '/items';
  let cart: Cart;
  if (quantity === undefined) {
    if (!code.trim() || code.length > barcodeMaxLength)
      throw Error('Mã vạch không hợp lệ.');
    try {
      cart = await addItem(s.cart.cart_id, code, 1);
    } catch (e) {
      if (
        e instanceof ApiError &&
        e.status === 404 &&
        e.detail === 'product not found'
      )
        throw Error('Không tìm thấy sản phẩm mang mã ' + code + '.');
      throw e;
    }
  } else {
    if (!Number.isSafeInteger(quantity) || quantity < 0)
      throw Error('Số lượng không hợp lệ.');
    cart = cartFrom(
      await request(
        path + '/' + encodeURIComponent(code),
        quantity ? 'PATCH' : 'DELETE',
        quantity ? { quantity } : undefined,
      ),
    );
  }
  await save({ cart });
}
export async function abandon() {
  const s = current();
  if (s.key || s.order) throw Error('Giỏ hàng đang thanh toán.');
  if (!s.cart) throw Error('Chưa mở giỏ hàng.');
  await request(cartPath(s.cart.cart_id), 'DELETE');
  await save(null);
}
export async function checkout() {
  const s = current();
  if (s.order || !s.cart?.items.length) return;
  const key = s.key ?? uuid.v4();
  await save({ ...s, key });
  let response: unknown;
  try {
    response = await requestCheckout(s.cart.cart_id, key);
  } catch (error) {
    if (isMissingCart(error)) {
      try {
        await save(null);
      } finally {
        useShop.setState({ session: null, ready: true, recovery: 'missing-cart' });
      }
      return;
    }
    if (error instanceof ApiError && [400, 409, 422].includes(error.status))
      await save({ cart: s.cart });
    throw error;
  }
  const result = await checkoutResult(response);
  await save({ ...s, key, ...result });
}

function requestCheckout(cartId: string, key: string) {
  return request('/orders/checkout', 'POST', { cart_id: cartId }, key);
}

async function checkoutResult(response: unknown) {
  const order = orderFrom(response);
  const payment =
    record(response).status === 'PAID'
      ? await fetchStatus(order.order_id)
      : statusFrom(response, order.order_id);
  return { order, payment };
}

async function fetchStatus(orderId: string) {
  return statusFrom(await request(orderPath(orderId) + '/status'), orderId);
}

export async function refresh() {
  const { session, busy } = useShop.getState();
  if (
    busy ||
    activePoll ||
    !session?.order ||
    session.payment?.status !== 'PENDING'
  )
    return;

  const poll: PaymentPoll = { stale: false };
  activePoll = poll;
  const isCurrent = () => !poll.stale && useShop.getState().session === session;
  try {
    const payment = await fetchStatus(session.order.order_id);
    if (!isCurrent()) return;
    if (payment.status === 'PENDING') {
      useShop.setState({ pollError: '' });
    } else {
      const persistStatus = async () => {
        if (!isCurrent() || useShop.getState().busy) return;
        poll.save = save({ ...session, payment });
        await poll.save;
      };
      const locks = browserLocks();
      if (locks) {
        await locks.request(storageKey, async () => {
          if (!await syncSharedSession()) await persistStatus();
        });
      } else {
        await persistStatus();
      }
    }
  } catch (error) {
    if (isCurrent()) useShop.setState({ pollError: errorMessage(error) });
  } finally {
    activePoll = undefined;
  }
}

export async function updatePayment(action: 'cancel' | 'pay') {
  const s = current();
  if (!s.order || s.payment?.status !== 'PENDING') return;
  if (action === 'pay' && (!__DEV__ || !config.demo)) return;
  if (activePoll?.save) {
    // The server already reported a terminal status; let it finish saving.
    await activePoll.save;
    return;
  }
  if (activePoll) activePoll.stale = true;

  const orderId = s.order.order_id;
  try {
    const response = await request(
      orderPath(orderId) + '/' + action,
      'POST',
      action === 'pay' ? { provider: 'SIMULATED' } : undefined,
    );
    await save({ ...s, payment: statusFrom(response, orderId) });
  } catch (error) {
    if (!(error instanceof ApiError) || ![409, 410].includes(error.status))
      throw error;
    const payment = await fetchStatus(orderId);
    if (payment.status === 'PENDING') throw error;
    await save({ ...s, payment });
  }
}

export async function finish(keepItems = true) {
  const s = current();
  if (s.payment?.status === 'PAID') {
    await save(null);
    return;
  }
  if (s.payment?.status !== 'EXPIRED' && s.payment?.status !== 'CANCELLED')
    return;

  // Checkout closes the server cart even when the payment expires.
  let cart = await createCart();
  const replacementId = cart.cart_id;
  try {
    if (keepItems) {
      for (const item of s.cart?.items ?? [])
        cart = await addItem(replacementId, item.barcode, item.quantity);
    }
    await save({ cart });
  } catch (error) {
    void request(cartPath(replacementId), 'DELETE').catch(() => {});
    throw error;
  }
}
