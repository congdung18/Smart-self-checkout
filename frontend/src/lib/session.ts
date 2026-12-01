import AsyncStorage from '@react-native-async-storage/async-storage';
import { uuid } from 'expo';
import { create } from 'zustand';
import {
  ApiError,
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
export async function start() {
  if (!config.store || !config.api)
    throw Error(
      'Cần cấu hình địa chỉ API và mã cửa hàng trong frontend/.env.local.',
    );
  const cart = cartFrom(
    await request('/carts', 'POST', { store_id: config.store }),
  );
  await save({ cart });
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
const id = encodeURIComponent;
export async function edit(code: string, quantity?: number) {
  const s = current();
  if (s.key || s.order) throw Error('Giỏ hàng đang thanh toán.');
  const path = '/carts/' + id(s.cart.cart_id) + '/items';
  let response;
  if (quantity === undefined) {
    if (!code.trim() || code.length > 64) throw Error('Mã vạch không hợp lệ.');
    try {
      response = await request(path, 'POST', { barcode: code, quantity: 1 });
    } catch (e) {
      if (e instanceof ApiError && e.status === 404)
        throw Error('Không tìm thấy sản phẩm mang mã ' + code + '.');
      throw e;
    }
  } else {
    if (!Number.isSafeInteger(quantity) || quantity < 0)
      throw Error('Số lượng không hợp lệ.');
    response = await request(
      path + '/' + id(code),
      quantity ? 'PATCH' : 'DELETE',
      quantity ? { quantity } : undefined,
    );
  }
  await save({ cart: cartFrom(response) });
}
export async function abandon() {
  const s = current();
  if (s.key || s.order) throw Error('Giỏ hàng đang thanh toán.');
  await request('/carts/' + id(s.cart.cart_id), 'DELETE');
  await save(null);
}
export async function checkout() {
  const s = current();
  if (s.order || !s.cart.items.length) return;
  const key = s.key ?? uuid.v4();
  await save({ ...s, key });
  let order: Order;
  try {
    order = orderFrom(
      await request(
        '/orders/checkout',
        'POST',
        { cart_id: s.cart.cart_id },
        key,
      ),
    );
  } catch (error) {
    if (error instanceof ApiError && [400, 422].includes(error.status))
      await save({ cart: s.cart });
    throw error;
  }
  await save({ ...s, key, order, payment: { status: 'PENDING' } });
}
export async function refresh(simulate = false) {
  const s = current();
  if (!s.order || s.payment?.status !== 'PENDING') return;
  const path = '/orders/' + id(s.order.order_id);
  const payment = statusFrom(
    simulate && __DEV__ && config.demo
      ? await request(path + '/pay', 'POST', { provider: 'SIMULATED' })
      : await request(path + '/status'),
  );
  if (payment.status !== 'PENDING') await save({ ...s, payment });
}
export async function finish() {
  const s = current();
  if (s.payment?.status === 'PAID') await save(null);
  else if (s.payment?.status === 'EXPIRED' || s.payment?.status === 'CANCELLED')
    await save({ cart: s.cart });
}
