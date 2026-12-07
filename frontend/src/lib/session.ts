import AsyncStorage from '@react-native-async-storage/async-storage';
import { uuid } from 'expo';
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

type Session = { cart: Cart; key?: string; order?: Order; payment?: Status };
const storageKey = JSON.stringify(['ssc-v1', config.api, config.store]);
export const useShop = create<{
  session: Session | null;
  ready: boolean;
  busy: boolean;
  error: string;
}>(() => ({ session: null, ready: false, busy: false, error: '' }));

async function save(session: Session | null) {
  if (session) await AsyncStorage.setItem(storageKey, JSON.stringify(session));
  else await AsyncStorage.removeItem(storageKey);
  useShop.setState({ session });
}
export async function run(action: () => Promise<void>) {
  if (useShop.getState().busy) return;
  useShop.setState({ busy: true, error: '' });
  try {
    await action();
  } catch (e) {
    useShop.setState({
      error:
        e instanceof Error ? e.message : 'Không thể kết nối. Vui lòng thử lại.',
    });
  } finally {
    useShop.setState({ busy: false });
  }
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
export async function restore() {
  const saved = await AsyncStorage.getItem(storageKey);
  if (saved) {
    const s = record(JSON.parse(saved));
    await save({
      cart: cartFrom(s.cart),
      key: typeof s.key === 'string' ? s.key : undefined,
      order: s.order ? orderFrom(s.order) : undefined,
      payment: s.payment ? statusFrom(s.payment) : undefined,
    });
  } else await start();
  useShop.setState({ ready: true });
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
  await request(cartPath(s.cart.cart_id), 'DELETE');
  await save(null);
}
export async function checkout() {
  const s = current();
  if (s.order || !s.cart.items.length) return;
  const key = s.key ?? uuid.v4();
  await save({ ...s, key });
  let response: unknown;
  try {
    response = await request(
      '/orders/checkout',
      'POST',
      { cart_id: s.cart.cart_id },
      key,
    );
  } catch (error) {
    if (error instanceof ApiError && [400, 409, 422].includes(error.status))
      await save({ cart: s.cart });
    throw error;
  }
  const order = orderFrom(response);
  const payment =
    record(response).status === 'PAID'
      ? await fetchStatus(order.order_id)
      : statusFrom(response, order.order_id);
  await save({ ...s, key, order, payment });
}

async function fetchStatus(orderId: string) {
  return statusFrom(await request(orderPath(orderId) + '/status'), orderId);
}

export async function refresh() {
  const s = current();
  if (!s.order || s.payment?.status !== 'PENDING') return;
  const payment = await fetchStatus(s.order.order_id);
  if (payment.status !== 'PENDING') await save({ ...s, payment });
}

export async function updatePayment(action: 'cancel' | 'pay') {
  const s = current();
  if (!s.order || s.payment?.status !== 'PENDING') return;
  if (action === 'pay' && (!__DEV__ || !config.demo)) return;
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
    await refresh();
    if (useShop.getState().session?.payment?.status === 'PENDING') throw error;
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
      for (const item of s.cart.items)
        cart = await addItem(replacementId, item.barcode, item.quantity);
    }
    await save({ cart });
  } catch (error) {
    void request(cartPath(replacementId), 'DELETE').catch(() => {});
    throw error;
  }
}
