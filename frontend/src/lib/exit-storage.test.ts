import { afterEach, beforeEach, expect, jest, test } from '@jest/globals';
import { CorruptExitEntry, exitStorage } from './exit-storage';
import { createExitSession } from './exit-session';

const original = Object.getOwnPropertyDescriptor(window, 'sessionStorage');
const entries = new Map<string, string>();
const browserStorage = {
  getItem: jest.fn((key: string) => entries.get(key) ?? null),
  setItem: (key: string, value: string) => {
    entries.set(key, value);
  },
  removeItem: jest.fn((key: string) => {
    entries.delete(key);
  }),
};
beforeEach(() => {
  Object.defineProperty(window, 'sessionStorage', {
    configurable: true,
    value: browserStorage,
  });
  entries.clear();
  jest.clearAllMocks();
});
afterEach(() => {
  if (original) Object.defineProperty(window, 'sessionStorage', original);
  else Reflect.deleteProperty(window, 'sessionStorage');
});

test.each([
  '{"state":"RESCAN","order_id":" "}',
  '{"state":"RESCAN"}',
  '{',
  '[]',
  'null',
  '{"state":"OPEN"}',
  '{"state":"PENDING","scanned_barcodes":[]}',
])(
  'damaged entry %s returns to QR input and preserves other keys',
  async (raw) => {
    exitStorage.save({ state: 'OPEN', attempt_id: 'first' });
    const [key] = entries.keys();
    entries.set(key, raw);
    entries.set('other', 'untouched');
    const session = createExitSession();
    await session.restore();
    expect(session.store.getState()).toMatchObject({
      phase: 'IDLE',
      message: expect.stringContaining('bị hỏng'),
    });
    expect([...entries]).toEqual([['other', 'untouched']]);
    expect(exitStorage.read()).toBeNull();
  },
);

test('a browser access error preserves the saved result for retry', async () => {
  exitStorage.save({ state: 'OPEN', attempt_id: 'first' });
  browserStorage.getItem.mockImplementationOnce(() => {
    throw Error('denied');
  });
  const session = createExitSession();
  await session.restore();
  expect(session.store.getState().phase).toBe('BLOCKED');
  expect(browserStorage.removeItem).not.toHaveBeenCalled();
  await session.restore();
  expect(session.store.getState()).toEqual({
    phase: 'OPEN',
    attempt: 'first',
    restored: true,
  });
});

test('one storage entry holds pending or OPEN with no leftover scan', () => {
  const randomId = jest.requireActual<{ randomUUID: () => string }>(
    'node:crypto',
  ).randomUUID;
  const pending = {
    state: 'PENDING' as const,
    order_id: 'order',
    idempotency_key: randomId(),
    scan_token: randomId(),
    scanned_barcodes: ['A', 'B', 'A'],
  };
  exitStorage.save(pending);
  expect(exitStorage.read()).toEqual(pending);
  const [key] = entries.keys();
  const signature = randomId().replaceAll('-', '').slice(0, 16);
  const qr = ['EXIT', 'other', '2026-01-01T00:00:00Z', signature].join('|');
  for (const invalid of [
    { ...pending, order_id: ' ' },
    { ...pending, scanned_barcodes: [qr] },
  ]) {
    expect(() => exitStorage.save(invalid)).toThrow(CorruptExitEntry);
    expect(exitStorage.read()).toEqual(pending);
    entries.set(key, JSON.stringify(invalid));
    expect(() => exitStorage.read()).toThrow(CorruptExitEntry);
    exitStorage.save(pending);
  }
  entries.set(key, JSON.stringify({ ...pending, order_id: undefined }));
  expect(() => exitStorage.read()).toThrow(CorruptExitEntry);
  exitStorage.save({ state: 'OPEN', attempt_id: 'first' });
  expect(entries.size).toBe(1);
  expect(exitStorage.read()).toEqual({ state: 'OPEN', attempt_id: 'first' });
  expect([...entries.values()].join('')).not.toContain(pending.scan_token);
});

test('rescan persists only the receipt identity', () => {
  const rescan = { state: 'RESCAN' as const, order_id: 'order' };
  const extra = { ...rescan, qr: 'receipt', scanned_barcodes: ['A'] };
  exitStorage.save(extra);
  expect([...entries.values()].map((raw) => JSON.parse(raw))).toEqual([rescan]);
  expect(exitStorage.read()).toEqual(rescan);
});
