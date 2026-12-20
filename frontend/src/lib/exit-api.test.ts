import { beforeEach, expect, jest, test } from '@jest/globals';
import { request } from './checkout';
import { exitApi, InvalidExitResponse } from './exit-api';

jest.mock('./checkout', () => ({
  ...jest.requireActual<typeof import('./checkout')>('./checkout'),
  request: jest.fn(),
}));
const send = jest.mocked(request);
const randomId = jest.requireActual<{ randomUUID: () => string }>(
  'node:crypto',
).randomUUID;
const pending = {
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
});

test('preview, products, start and finish preserve the server contract and key', async () => {
  const deadline = new Date().toISOString();
  send
    .mockResolvedValueOnce({ order_id: 'order', exit_expires_at: deadline })
    .mockResolvedValueOnce({ items: [{ barcode: 'A', name: 'Milk' }] })
    .mockResolvedValueOnce({
      scan_token: pending.scan_token,
      finish_by: deadline,
    })
    .mockResolvedValueOnce(match);
  expect(await exitApi.preview('receipt')).toEqual({
    order: 'order',
    expires: Date.parse(deadline),
  });
  expect(await exitApi.products()).toEqual([{ barcode: 'A', name: 'Milk' }]);
  expect(await exitApi.start('receipt', pending.idempotency_key)).toEqual({
    token: pending.scan_token,
    deadline: Date.parse(deadline),
  });
  expect(await exitApi.finish(pending)).toMatchObject({
    matched: true,
    attempt: match.attempt_id,
  });
  expect(send.mock.calls[2][3]).toBe(pending.idempotency_key);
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
