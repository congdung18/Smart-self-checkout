import { Platform } from 'react-native';
import Constants from 'expo-constants';

const checkout = Constants.expoConfig?.extra?.checkout as
  | {
      api?: string;
      store?: string;
      bankSchemes?: string;
      demo: boolean;
      exitSimulator?: boolean;
    }
  | undefined;

export const config = {
  api: checkout?.api?.trim().replace(/\/$/, ''),
  store: checkout?.store?.trim(),
  bankSchemes: (checkout?.bankSchemes ?? '')
    .toLowerCase()
    .split(',')
    .map((s) => s.trim())
    .filter(Boolean),
  exitSimulator:
    __DEV__ && Platform.OS === 'web' && checkout?.exitSimulator === true,
  demo: checkout?.demo === true,
  pollMs: 2000,
  scanMs: 500,
  timeoutMs: 15000,
};

export const barcodeMaxLength = 64; // products.barcode in the Phase 1 schema

export type Item = {
  barcode: string;
  name: string;
  price: number;
  quantity: number;
  subtotal?: number;
};
export type Cart = { cart_id: string; items: Item[]; total_amount: number };
export type Order = {
  order_id: string;
  expires_at: string;
  total_amount: number;
  vietqr: { qr_url: string; deep_link: string };
};
export type Status =
  | { status: 'PENDING' | 'EXPIRED' | 'CANCELLED' }
  | { status: 'PAID'; receipt: { exit_qr_payload: string } };
export function record(value: unknown): Record<string, unknown> {
  if (!value || typeof value !== 'object' || Array.isArray(value))
    throw Error('Phản hồi không hợp lệ.');
  return value as Record<string, unknown>;
}
function string(value: unknown) {
  if (typeof value !== 'string' || !value.trim())
    throw Error('Thiếu dữ liệu từ máy chủ.');
  return value;
}
function amount(value: unknown) {
  if (typeof value !== 'number' || !Number.isSafeInteger(value) || value < 0)
    throw Error('Giá trị không hợp lệ.');
  return value;
}
export function cartFrom(value: unknown): Cart {
  const c = record(value);
  if (!Array.isArray(c.items)) throw Error('Giỏ hàng không hợp lệ.');
  const items = c.items.map((raw) => {
    const i = record(raw);
    const quantity = amount(i.quantity);
    if (!quantity) throw Error('Số lượng không hợp lệ.');
    return {
      barcode: string(i.barcode),
      name: string(i.name ?? i.product_name),
      price: amount(i.unit_price ?? i.price),
      quantity,
      ...(i.subtotal === undefined ? {} : { subtotal: amount(i.subtotal) }),
    };
  });
  return {
    cart_id: string(c.cart_id),
    total_amount: amount(c.total_amount),
    items,
  };
}
export function orderFrom(value: unknown): Order {
  const o = record(value),
    qr = record(o.vietqr);
  const expires_at = string(o.expires_at),
    qr_url = string(qr.qr_url);
  if (!Number.isFinite(Date.parse(expires_at)) || !/^https:\/\//i.test(qr_url))
    throw Error('Thông tin VietQR không hợp lệ.');
  return {
    order_id: string(o.order_id),
    expires_at,
    total_amount: amount(o.total_amount),
    vietqr: { qr_url, deep_link: string(qr.deep_link) },
  };
}
export function statusFrom(value: unknown, orderId?: string): Status {
  const o = record(value);
  if (orderId !== undefined && o.order_id !== orderId)
    throw Error('Trạng thái trả về cho đơn hàng khác.');
  if (o.status === 'PAID')
    return {
      status: o.status,
      receipt: { exit_qr_payload: string(record(o.receipt).exit_qr_payload) },
    };
  if (
    o.status === 'EXPIRED' ||
    o.status === 'CANCELLED' ||
    o.status === 'PENDING'
  )
    return { status: o.status };
  throw Error('Trạng thái thanh toán không hợp lệ.');
}
export function bankLinkAllowed(link: string) {
  const scheme = /^([a-z][a-z0-9+.-]*):/i.exec(link)?.[1].toLowerCase();
  return (
    /^https:\/\//i.test(link) ||
    (!!scheme &&
      !['javascript', 'data', 'file', 'intent', 'http'].includes(scheme) &&
      config.bankSchemes.includes(scheme))
  );
}
export class ApiError extends Error {
  constructor(
    public status: number,
    public detail?: string,
    public confirmedAt?: string,
    public headers?: Headers,
  ) {
    super(detail || 'Máy chủ trả về lỗi (' + status + ').');
  }
}
export async function request(...args: Parameters<typeof requestWithHeaders>) {
  return (await requestWithHeaders(...args)).data;
}
export async function requestWithHeaders(
  path: string,
  method = 'GET',
  body?: unknown,
  key?: string,
  bearer?: string,
): Promise<{ data: unknown; headers: Headers }> {
  if (!config.api) throw Error('Chưa cấu hình EXPO_PUBLIC_API_URL.');
  const controller = new AbortController();
  const timer = setTimeout(() => controller.abort(), config.timeoutMs);
  try {
    const head = method === 'HEAD';
    const response = await fetch(config.api + path, {
      method,
      cache: head ? 'no-store' : undefined,
      signal: controller.signal,
      headers: {
        ...(!head && { 'Content-Type': 'application/json' }),
        ...(key ? { 'Idempotency-Key': key } : {}),
        ...(bearer ? { Authorization: 'Bearer ' + bearer } : {}),
      },
      body: body === undefined ? undefined : JSON.stringify(body),
    }).catch((error: unknown) => {
      if (controller.signal.aborted)
        throw Error('Máy chủ phản hồi quá chậm. Vui lòng thử lại.');
      if (error instanceof TypeError)
        throw Error('Mất kết nối đến máy chủ. Vui lòng kiểm tra mạng và thử lại.');
      throw error;
    });
    if (!response.ok) {
      const body =
        !head && response.status < 500
          ? await response.json().catch(() => null)
          : null;
      throw new ApiError(
        response.status,
        typeof body?.error === 'string' ? body.error : undefined,
        typeof body?.confirmed_at === 'string' ? body.confirmed_at : undefined,
        response.headers,
      );
    }
    const data = head || response.status === 204 ? null : await response.json();
    return { data, headers: response.headers };
  } finally {
    clearTimeout(timer);
  }
}
export function acceptScan(
  previous: { code: string; time: number },
  code: string,
  time: number,
) {
  return (
    !!code.trim() &&
    code.length <= barcodeMaxLength &&
    (previous.code !== code || time - previous.time >= config.scanMs)
  );
}
