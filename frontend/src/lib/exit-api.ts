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
export const expiredQRMessage = 'Mã ra cổng đã hết hạn.';
const messages: Record<string, string> = {
  INVALID_EXIT_QR: 'Mã ra cổng không hợp lệ.',
  ORDER_NOT_PAID: 'Đơn hàng chưa thanh toán.',
  EXIT_QR_EXPIRED: expiredQRMessage,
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
  const raw = nonempty(value);
  if (!validExitTimestamp(raw)) invalid();
  const time = Date.parse(raw);
  return Number.isFinite(time) ? time : invalid();
}
// Mirror exitqr.LooksLikeExitPayload without authenticating the receipt.
const exitTimestamp =
  /^(\d{4}-\d\d-\d\d)T(\d{1,2}):(\d\d):(\d\d)(?:[.,]\d+)?(?:Z|[+-](\d\d):(\d\d))$/;
function validExitTimestamp(value: string) {
  const parts = exitTimestamp.exec(value);
  if (!parts) return false;
  const [, date, hour, minute, second, zoneHour = '0', zoneMinute = '0'] =
    parts;
  // Round-trip the calendar date before applying any offset. JS normalizes Feb 30.
  const day = new Date(date + 'T00:00:00Z');
  return (
    Number.isFinite(day.getTime()) &&
    day.toISOString().startsWith(date) &&
    Number(hour) < 24 &&
    Number(minute) < 60 &&
    Number(second) < 60 &&
    // Go time.Parse permits inclusive bounds for the offset only.
    Number(zoneHour) <= 24 &&
    Number(zoneMinute) <= 60
  );
}
const exitSignatureBytes = 16;
function exitPayloadOrder(code: string) {
  if (!code.startsWith('EXIT|')) return;
  const parts = code.split('|');
  if (
    parts.length === 4 &&
    parts[1] &&
    validExitTimestamp(parts[2]) &&
    new TextEncoder().encode(parts[3]).length === exitSignatureBytes
  )
    return parts[1];
}

// Preview returns these codes only after verifying the submitted QR.
// Use its order ID solely to correlate that response with the saved session.
export function terminalPreviewOrder(qr: string, error: unknown) {
  if (!(error instanceof ApiError)) return;
  if (
    (error.status === 409 && error.detail === 'EXIT_ALREADY_CONFIRMED') ||
    (error.status === 410 && error.detail === 'EXIT_QR_EXPIRED')
  )
    return exitPayloadOrder(qr);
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
    exitPayloadOrder(code) === undefined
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
const serverTimeHeader = 'X-Exit-Server-Time';

export const exitApi = {
  async serverTime() {
    const { headers } = await requestWithHeaders(base + '/products', 'HEAD');
    return timestamp(headers.get(serverTimeHeader));
  },
  async preview(qr: string) {
    const { data, headers } = await requestWithHeaders(
      base + '/preview',
      'POST',
      {
        exit_qr_payload: qr,
      },
    );
    const preview = record(data);
    const clock = headers.get(serverTimeHeader);
    return {
      order: nonempty(preview.order_id),
      expires: timestamp(preview.exit_expires_at),
      maxItems: requiredLimit(headers),
      serverTime: clock === null ? undefined : timestamp(clock),
    };
  },
  async products(): Promise<Product[]> {
    const { items } = record(await request(base + '/products'));
    if (!Array.isArray(items)) invalid();
    const products: Product[] = [];
    for (const item of items) {
      if (!item || typeof item !== 'object' || Array.isArray(item)) continue;
      const { barcode, name } = item;
      if (validBarcode(barcode) && typeof name === 'string' && name.trim())
        products.push({ barcode, name });
    }
    return products;
  },
  async start(qr: string, key: string) {
    // Charge the whole round trip to the scan so a slow response never adds time.
    const sentAtMs = performance.now();
    const { data, headers } = await requestWithHeaders(
      verify,
      'POST',
      { action: 'start', exit_qr_payload: qr },
      key,
    );
    const started = record(data);
    const startedAt = timestamp(headers.get('X-Exit-Scan-Started-At'));
    const deadline = timestamp(started.finish_by);
    if (deadline <= startedAt) invalid();
    return {
      token: nonempty(started.scan_token),
      startedAt,
      deadline,
      motionDeadlineMs: sentAtMs + (deadline - startedAt),
      maxItems: requiredLimit(headers),
    };
  },
  async finish({ idempotency_key, scan_token, scanned_barcodes }: Pending) {
    const { data, headers } = await requestWithHeaders(
      verify,
      'POST',
      { action: 'finish', scan_token, scanned_barcodes },
      idempotency_key,
    );
    const result = parseFinish(data, scanned_barcodes);
    const canCheck = headers
      .get('Allow')
      ?.split(',')
      .some((method) => method.trim() === 'HEAD');
    return {
      ...result,
      ...(!result.matched && canCheck
        ? {
            checkRescan: async () => {
              const response = await requestWithHeaders(
                verify,
                'HEAD',
                undefined,
                undefined,
                scan_token,
              );
              return timestamp(response.headers.get(serverTimeHeader));
            },
          }
        : {}),
    };
  },
};

function parseFinish(raw: unknown, barcodes: string[]) {
  const reply = responseRecord(raw);
  const checkedAt = timestamp(reply.checked_at);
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
    checkedAt,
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
