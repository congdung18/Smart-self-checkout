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
  const headers = new Headers({ 'X-Exit-Max-Scan-Items': '27' });
  sendWithHeaders
    .mockResolvedValueOnce({
      headers,
      data: { order_id: 'order', exit_expires_at: deadline },
    })
    .mockResolvedValueOnce({
      headers,
      data: { scan_token: pending.scan_token, finish_by: deadline },
    });
  send
    .mockResolvedValueOnce({ items: [{ barcode: 'A', name: 'Milk' }] })
    .mockResolvedValueOnce(match);
  expect(await exitApi.preview('receipt')).toEqual({
    order: 'order',
    expires: Date.parse(deadline),
    maxItems: 27,
  });
  expect(await exitApi.products()).toEqual([{ barcode: 'A', name: 'Milk' }]);
  expect(await exitApi.start('receipt', pending.idempotency_key)).toEqual({
    token: pending.scan_token,
    deadline: Date.parse(deadline),
    maxItems: 27,
  });
  expect(await exitApi.finish(pending)).toMatchObject({
    matched: true,
    attempt: match.attempt_id,
  });
  expect(sendWithHeaders.mock.calls[1][3]).toBe(pending.idempotency_key);
  expect(send).toHaveBeenLastCalledWith(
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

test.each(['', '0', '-1', '1.5', '1e4', '9007199254740992'])(
  'rejects an invalid batch limit %s',
  async (value) => {
    sendWithHeaders.mockResolvedValueOnce({
      headers: new Headers({ 'X-Exit-Max-Scan-Items': value }),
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
  send.mockResolvedValueOnce(reply);
  await expect(exitApi.finish(pending)).rejects.toBeInstanceOf(
    InvalidExitResponse,
  );
});

test('a valid discrepancy can contain an unknown item and an unscanned purchase', async () => {
  send.mockResolvedValueOnce({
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
  });
  const result = await exitApi.finish({ ...pending, scanned_barcodes: ['B'] });
  expect(result.matched).toBe(false);
  expect(result.rows[1]).toMatchObject({ status: 'UNEXPECTED', name: null });
});
