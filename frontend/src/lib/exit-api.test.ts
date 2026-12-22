import { beforeEach, expect, jest, test } from '@jest/globals';
import { request, requestWithHeaders } from './checkout';
import { exitApi, InvalidExitResponse, validBarcode } from './exit-api';

jest.mock('./checkout', () => ({
  ...jest.requireActual<typeof import('./checkout')>('./checkout'),
  request: jest.fn(),
  requestWithHeaders: jest.fn(),
}));
const send = jest.mocked(request);
const sendWithHeaders = jest.mocked(requestWithHeaders);
const randomId = jest.requireActual<{ randomUUID: () => string }>(
  'node:crypto',
).randomUUID;
const pending = {
  order_id: 'order',
  idempotency_key: randomId(),
  scan_token: randomId(),
  scanned_barcodes: ['A', 'A'],
};
const row = {
  barcode: 'A',
  product_name: 'Milk',
  expected: 2,
  scanned: 2,
  delta: 0,
  status: 'MATCH',
};
const match = {
  attempt_id: randomId(),
  order_id: 'order',
  checked_at: new Date().toISOString(),
  result: 'MATCH',
  comparison: [row],
};
beforeEach(() => {
  send.mockReset();
  sendWithHeaders.mockReset();
});

test('preview, products, start and finish preserve the server contract and key', async () => {
  const deadline = new Date().toISOString();
  const headers = new Headers({
    'X-Exit-Max-Scan-Items': '27',
    'X-Exit-Server-Time': new Date(Date.parse(deadline) - 60000).toISOString(),
    'X-Exit-Scan-Started-At': new Date(
      Date.parse(deadline) - 30000,
    ).toISOString(),
  });
  sendWithHeaders
    .mockResolvedValueOnce({
      headers,
      data: { order_id: 'order', exit_expires_at: deadline },
    })
    .mockResolvedValueOnce({
      headers,
      data: { scan_token: pending.scan_token, finish_by: deadline },
    });
  send.mockResolvedValueOnce({ items: [{ barcode: 'A', name: 'Milk' }] });
  sendWithHeaders.mockResolvedValueOnce({
    data: match,
    headers: new Headers(),
  });
  expect(await exitApi.preview('receipt')).toEqual({
    order: 'order',
    expires: Date.parse(deadline),
    serverTime: Date.parse(deadline) - 60000,
    maxItems: 27,
  });
  expect(await exitApi.products()).toEqual([{ barcode: 'A', name: 'Milk' }]);
  expect(await exitApi.start('receipt', pending.idempotency_key)).toEqual({
    token: pending.scan_token,
    startedAt: Date.parse(deadline) - 30000,
    deadline: Date.parse(deadline),
    motionDeadlineMs: expect.any(Number),
    maxItems: 27,
  });
  expect(await exitApi.finish(pending)).toMatchObject({
    matched: true,
    attempt: match.attempt_id,
    checkedAt: Date.parse(match.checked_at),
  });
  expect(sendWithHeaders.mock.calls[1][3]).toBe(pending.idempotency_key);
  expect(sendWithHeaders).toHaveBeenLastCalledWith(
    '/exit-simulator/verify',
    'POST',
    {
      action: 'finish',
      scan_token: pending.scan_token,
      scanned_barcodes: ['A', 'A'],
    },
    pending.idempotency_key,
  );
});

test('the clock probe sends no QR, order or idempotency key', async () => {
  const now = new Date();
  sendWithHeaders.mockResolvedValueOnce({
    headers: new Headers({ 'X-Exit-Server-Time': now.toISOString() }),
    data: null,
  });
  expect(await exitApi.serverTime()).toBe(now.getTime());
  expect(sendWithHeaders).toHaveBeenCalledWith(
    '/exit-simulator/products',
    'HEAD',
  );
});

test.each([null, 'invalid'])(
  'only a legacy preview may omit the clock header (%s)',
  async (value) => {
    const headers = new Headers({ 'X-Exit-Max-Scan-Items': '2' });
    if (value !== null) headers.set('X-Exit-Server-Time', value);
    sendWithHeaders
      .mockResolvedValueOnce({
        headers,
        data: { order_id: 'order', exit_expires_at: new Date().toISOString() },
      })
      .mockResolvedValueOnce({ headers, data: null });
    if (value === null) {
      expect(await exitApi.preview('receipt')).toMatchObject({
        order: 'order',
        serverTime: undefined,
      });
    } else {
      await expect(exitApi.preview('receipt')).rejects.toBeInstanceOf(
        InvalidExitResponse,
      );
    }
    await expect(exitApi.serverTime()).rejects.toBeInstanceOf(
      InvalidExitResponse,
    );
  },
);

test.each(['', '0', '-1', '1.5', '1e4', '9007199254740992'])(
  'rejects an invalid batch limit %s',
  async (value) => {
    sendWithHeaders.mockResolvedValueOnce({
      headers: new Headers({
        'X-Exit-Max-Scan-Items': value,
        'X-Exit-Server-Time': new Date().toISOString(),
      }),
      data: { order_id: 'order', exit_expires_at: new Date().toISOString() },
    });
    await expect(exitApi.preview('receipt')).rejects.toBeInstanceOf(
      InvalidExitResponse,
    );
  },
);

test('rejects other receipt payloads but allows ordinary EXIT barcodes', () => {
  const signature = randomId().replaceAll('-', '').slice(0, 16);
  for (const time of [
    '2026-01-01T00:00:00Z',
    '2026-01-01T00:00:00.123+07:00',
    '2024-02-29T3:00:00,123-07:00',
  ]) {
    expect(validBarcode(['EXIT', 'other', time, signature].join('|'))).toBe(
      false,
    );
  }
  expect(validBarcode('EXIT|SKU')).toBe(true);
  expect(validBarcode('EXIT|A|B|C')).toBe(true);
});

test.each([
  null,
  {},
  { ...match, checked_at: 'invalid' },
  { ...match, comparison: [] },
  { ...match, comparison: [null] },
  { ...match, comparison: [row, row] },
  { ...match, comparison: [{ ...row, barcode: 'B' }] },
  { ...match, result: 'MISMATCH' },
  { ...match, comparison: [{ ...row, status: 'EXCESS' }] },
])('rejects an invalid finish response %#', async (reply) => {
  sendWithHeaders.mockResolvedValueOnce({
    data: reply,
    headers: new Headers(),
  });
  await expect(exitApi.finish(pending)).rejects.toBeInstanceOf(
    InvalidExitResponse,
  );
});

test('a valid discrepancy can contain an unknown item and an unscanned purchase', async () => {
  sendWithHeaders.mockResolvedValueOnce({
    headers: new Headers({ Allow: 'POST, HEAD, OPTIONS' }),
    data: {
      ...match,
      result: 'MISMATCH',
      comparison: [
        { ...row, scanned: 0, delta: -2, status: 'MISSING' },
        {
          barcode: 'B',
          product_name: null,
          expected: 0,
          scanned: 1,
          delta: 1,
          status: 'UNEXPECTED',
        },
      ],
    },
  });
  const result = await exitApi.finish({ ...pending, scanned_barcodes: ['B'] });
  expect(result.matched).toBe(false);
  expect(result.rows[1]).toMatchObject({ status: 'UNEXPECTED', name: null });
  sendWithHeaders.mockResolvedValueOnce({
    headers: new Headers({ 'X-Exit-Server-Time': match.checked_at }),
    data: null,
  });
  expect(await result.checkRescan?.()).toBe(Date.parse(match.checked_at));
  expect(sendWithHeaders).toHaveBeenLastCalledWith(
    '/exit-simulator/verify',
    'HEAD',
    undefined,
    undefined,
    pending.scan_token,
  );
});

test('a bad product does not hide other products or an impossible receipt date', async () => {
  const signature = randomId().replaceAll('-', '').slice(0, 16);
  const code = (time: string) => ['EXIT', 'sku', time, signature].join('|');
  const ordinary = { barcode: 'A', name: 'Milk' };
  const unusual = { barcode: code('2026-02-30T00:00:00Z'), name: 'Tea' };
  expect(validBarcode(unusual.barcode)).toBe(true);
  send.mockResolvedValueOnce({
    items: [
      ordinary,
      null,
      { barcode: 'B', name: ' ' },
      { barcode: '', name: 'Sugar' },
      { barcode: code('2024-02-29T00:00:00Z'), name: 'Receipt' },
      unusual,
    ],
  });
  expect(await exitApi.products()).toEqual([ordinary, unusual]);
  send.mockResolvedValueOnce({ items: null });
  await expect(exitApi.products()).rejects.toBeInstanceOf(InvalidExitResponse);
});

test('start measures the server window from request dispatch despite client clock skew', async () => {
  jest.useFakeTimers();
  try {
    const start = Date.now();
    const duration = 120000;
    jest.setSystemTime(start - duration);
    const sent = performance.now();
    sendWithHeaders.mockImplementationOnce(async () => {
      jest.advanceTimersByTime(350);
      return {
        headers: new Headers({
          'X-Exit-Max-Scan-Items': '150',
          'X-Exit-Scan-Started-At': new Date(start).toISOString(),
        }),
        data: {
          scan_token: pending.scan_token,
          finish_by: new Date(start + duration).toISOString(),
        },
      };
    });
    const scan = await exitApi.start('receipt', pending.idempotency_key);
    expect(scan.startedAt).toBe(start);
    expect(scan.motionDeadlineMs).toBe(sent + duration);
    jest.setSystemTime(start + duration);
    expect(scan.motionDeadlineMs - performance.now()).toBe(duration - 350);
  } finally {
    jest.useRealTimers();
  }
});

test.each([null, 'bad', '2026-02-30T00:00:00Z', '2026-04-01T00:00:00Z'])(
  'rejects a missing, invalid or non-positive server scan window (%s)',
  async (value) => {
    const headers = new Headers({ 'X-Exit-Max-Scan-Items': '2' });
    if (value !== null) headers.set('X-Exit-Scan-Started-At', value);
    sendWithHeaders.mockResolvedValueOnce({
      headers,
      data: {
        scan_token: pending.scan_token,
        finish_by: '2026-04-01T00:00:00Z',
      },
    });
    await expect(
      exitApi.start('receipt', pending.idempotency_key),
    ).rejects.toBeInstanceOf(InvalidExitResponse);
  },
);
