import {
  ApiError,
  barcodeMaxLength,
  record,
  request,
  requestWithHeaders,
} from './checkout';

const base = '/exit-simulator';
const verify = base + '/verify';
export type Product = { barcode: string; name: string };
export type Pending = {
  order_id: string;
  idempotency_key: string;
  scan_token: string;
  scanned_barcodes: string[];
};
export const statusLabels = {
  MATCH: 'Khớp',
  MISSING: 'Thiếu',
  EXCESS: 'Thừa',
  UNEXPECTED: 'Chưa mua',
};
export type Comparison = {
  barcode: string;
  name: string | null;
  expected: number;
  scanned: number;
  delta: number;
  status: keyof typeof statusLabels;
};
const messages: Record<string, string> = {
  INVALID_EXIT_QR: 'Mã ra cổng không hợp lệ.',
  ORDER_NOT_PAID: 'Đơn hàng chưa thanh toán.',
  EXIT_QR_EXPIRED: 'Mã ra cổng đã hết hạn.',
  SCAN_DEADLINE_EXCEEDED: 'Đã hết thời gian quét. Vui lòng bắt đầu lại.',
  EXIT_ALREADY_CONFIRMED: 'Đơn hàng đã qua cổng.',
  STORE_MISMATCH: 'Mã thuộc cửa hàng khác.',
  IDEMPOTENCY_CONFLICT: 'Lượt quét bị xung đột. Vui lòng xác thực lại.',
  INVALID_REQUEST: 'Dữ liệu lượt quét không hợp lệ.',
};
export function exitError(error: unknown) {
  if (error instanceof InvalidExitResponse) return error.message;
  if (error instanceof ApiError) {
    if (error.status === 404)
      return 'Chức năng kiểm tra tại cổng chưa được bật.';
    const code = error.detail;
    if (code && Object.hasOwn(messages, code)) {
      const at = error.confirmedAt && Date.parse(error.confirmedAt);
      return code === 'EXIT_ALREADY_CONFIRMED' && at
        ? messages[code] + ' ' + new Date(at).toLocaleString('vi-VN')
        : messages[code];
    }
  }
  return 'Không thể xác nhận với máy chủ. Vui lòng thử lại.';
}
export class InvalidExitResponse extends Error {}

export function scanLimit(headers?: Headers) {
  const raw = headers?.get('X-Exit-Max-Scan-Items');
  if (!raw || !/^[1-9]\d*$/.test(raw)) return;
  const limit = Number(raw);
  if (Number.isSafeInteger(limit)) return limit;
}

function requiredLimit(headers: Headers) {
  const limit = scanLimit(headers);
  if (!limit)
    throw new InvalidExitResponse(
      'Không đọc được giới hạn số món. Hãy kiểm tra phiên bản API và cấu hình máy chủ.',
    );
  return limit;
}

function invalid(): never {
  throw new InvalidExitResponse('Phản hồi kiểm tra hàng hóa không hợp lệ.');
}
function nonempty(value: unknown) {
  return typeof value === 'string' && value.trim() ? value : invalid();
}
function timestamp(value: unknown) {
  const time = Date.parse(nonempty(value));
  return Number.isFinite(time) ? time : invalid();
}
// Mirror exitqr.LooksLikeExitPayload without authenticating the receipt.
const exitTimestamp =
  /^\d{4}-\d\d-\d\dT\d{1,2}:\d\d:\d\d(?:[.,]\d+)?(?:Z|[+-]\d\d:\d\d)$/;
const exitSignatureBytes = 16;
function looksLikeExitPayload(code: string) {
  if (!code.startsWith('EXIT|')) return false;
  const parts = code.split('|');
  return (
    parts.length === 4 &&
    !!parts[1] &&
    exitTimestamp.test(parts[2]) &&
    new TextEncoder().encode(parts[3]).length === exitSignatureBytes
  );
}

export function validBarcode(code: unknown): code is string {
  return (
    typeof code === 'string' &&
    !!code.trim() &&
    code === code.trim() &&
    // Go's strings.TrimSpace also strips NEXT LINE, unlike JS trim().
    !code.startsWith('\u0085') &&
    !code.endsWith('\u0085') &&
    !code.includes('\0') &&
    Array.from(code).length <= barcodeMaxLength &&
    !looksLikeExitPayload(code)
  );
}
function comparisonRow(raw: unknown): Comparison {
  const { barcode, product_name, expected, scanned, delta, status } =
    responseRecord(raw);
  if (
    !validBarcode(barcode) ||
    typeof status !== 'string' ||
    !Object.hasOwn(statusLabels, status) ||
    typeof expected !== 'number' ||
    typeof scanned !== 'number' ||
    !Number.isSafeInteger(expected) ||
    !Number.isSafeInteger(scanned) ||
    expected < 0 ||
    scanned < 0 ||
    typeof delta !== 'number' ||
    delta !== scanned - expected ||
    (status === 'MATCH') !== (delta === 0) ||
    (status === 'MISSING') !== delta < 0 ||
    (status === 'UNEXPECTED') !== (delta > 0 && expected === 0) ||
    (expected === 0 && scanned === 0)
  )
    invalid();
  return {
    barcode,
    name: product_name === null ? null : nonempty(product_name),
    expected,
    scanned,
    delta,
    status: status as Comparison['status'],
  };
}
export const exitApi = {
  async preview(qr: string) {
    const { data, headers } = await requestWithHeaders(
      base + '/preview',
      'POST',
      {
        exit_qr_payload: qr,
      },
    );
    const preview = record(data);
    return {
      order: nonempty(preview.order_id),
      expires: timestamp(preview.exit_expires_at),
      maxItems: requiredLimit(headers),
    };
  },
  async products(): Promise<Product[]> {
    const { items } = record(await request(base + '/products'));
    if (!Array.isArray(items)) invalid();
    return items.map((item) => {
      const { barcode, name } = record(item);
      if (!validBarcode(barcode)) invalid();
      return { barcode, name: nonempty(name) };
    });
  },
  async start(qr: string, key: string) {
    const { data, headers } = await requestWithHeaders(
      verify,
      'POST',
      { action: 'start', exit_qr_payload: qr },
      key,
    );
    const started = record(data);
    return {
      token: nonempty(started.scan_token),
      deadline: timestamp(started.finish_by),
      maxItems: requiredLimit(headers),
    };
  },
  async finish({ idempotency_key, scan_token, scanned_barcodes }: Pending) {
    const reply = await request(
      verify,
      'POST',
      { action: 'finish', scan_token, scanned_barcodes },
      idempotency_key,
    );
    return parseFinish(reply, scanned_barcodes);
  },
};

function parseFinish(raw: unknown, barcodes: string[]) {
  const reply = responseRecord(raw);
  timestamp(reply.checked_at);
  const { result, comparison } = reply;
  if (
    (result !== 'MATCH' && result !== 'MISMATCH') ||
    !Array.isArray(comparison) ||
    !comparison.length
  )
    invalid();
  const rows = comparison.map(comparisonRow);
  // A partial comparison must never authorize passage.
  const counts = new Map<string, number>();
  for (const code of barcodes) counts.set(code, (counts.get(code) ?? 0) + 1);
  const seen = new Set<string>();
  for (const row of rows) {
    if (seen.has(row.barcode) || row.scanned !== (counts.get(row.barcode) ?? 0))
      invalid();
    seen.add(row.barcode);
    counts.delete(row.barcode);
  }
  if (counts.size) invalid();
  if ((result === 'MATCH') !== rows.every((row) => row.status === 'MATCH'))
    invalid();
  return {
    matched: result === 'MATCH',
    attempt: nonempty(reply.attempt_id),
    order: nonempty(reply.order_id),
    rows,
  };
}

function responseRecord(value: unknown) {
  try {
    return record(value);
  } catch {
    return invalid();
  }
}
