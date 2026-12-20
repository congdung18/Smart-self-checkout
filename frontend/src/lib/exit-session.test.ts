import { afterEach, expect, jest, test } from '@jest/globals';
import { ApiError } from './checkout';
import { exitApi, validBarcode } from './exit-api';
import { createExitSession } from './exit-session';
import type { exitStorage } from './exit-storage';

type Saved = ReturnType<typeof exitStorage.read>;
const match = { matched: true, attempt: 'first', order: 'order', rows: [] };
const mismatch = { ...match, matched: false };
function setup() {
  let saved: Saved = null;
  const storage = {
    read: () => saved,
    save: jest.fn<typeof exitStorage.save>((entry) => {
      saved = JSON.parse(JSON.stringify(entry));
    }),
    clear: jest.fn(() => {
      saved = null;
    }),
  };
  const api = {
    preview: jest
      .fn<typeof exitApi.preview>()
      .mockResolvedValue({ order: 'order', expires: Date.now() + 10000 }),
    products: jest
      .fn<typeof exitApi.products>()
      .mockResolvedValue([{ barcode: 'A', name: 'Milk' }]),
    start: jest.fn<typeof exitApi.start>().mockResolvedValue({
      token: jest
        .requireActual<{ randomUUID: () => string }>('node:crypto')
        .randomUUID(),
      deadline: Date.now() + 30000,
    }),
    finish: jest.fn<typeof exitApi.finish>().mockResolvedValue(match),
  };
  let serial = 0;
  const create = () => createExitSession(api, storage, () => String(++serial));
  const session = create();
  session.restore();
  const state = session.store.getState;
  async function scan(codes: string[]) {
    codes.forEach(session.add);
    const batch = state();
    if (batch.phase !== 'LOADING') throw Error('Expected a loaded batch');
    await session.start();
    for (const unit of batch.units) {
      session.readUnit(unit.id);
      await session.cleared(unit.id);
    }
  }
  return { session, api, storage, create, state, scan };
}
afterEach(() => {
  jest.useRealTimers();
});

test('empty, invalid or removed units do not start the conveyor', async () => {
  const { session, api } = setup();
  await session.preview('receipt');
  session.add('A');
  session.edit('1', 'remove');
  for (const code of ['  ', 'X'.repeat(65), 'X\0']) session.add(code);
  await session.start();
  expect(api.start).not.toHaveBeenCalled();
  expect(validBarcode('X'.repeat(64))).toBe(true);
});

test('a failed read stops at the same unit; equal barcodes and unknown items keep their order', async () => {
  const { session, api, state } = setup();
  await session.preview('receipt');
  session.add('A');
  session.add('A');
  session.add(' unknown ');
  session.edit('2', 'toggle-read-error');
  const starting = session.start();
  session.add('ignored');
  session.readUnit('1');
  expect(state().phase).toBe('STARTING');
  await starting;
  session.readUnit('1');
  session.readUnit('1');
  session.cleared('1');
  session.readUnit('2');
  session.readUnit('2');
  session.readUnit('3');
  session.cleared('2');
  expect(state()).toMatchObject({ phase: 'PAUSED', read: ['A'] });
  expect(api.finish).not.toHaveBeenCalled();
  session.readUnit('2', 'reposition');
  session.cleared('2');
  session.readUnit('3');
  const verifying = session.cleared('3');
  session.reset();
  session.add('ignored');
  session.cleared('3');
  await session.start();
  await verifying;
  expect(api.finish).toHaveBeenCalledTimes(1);
  expect(api.finish.mock.calls[0][0]).toMatchObject({
    idempotency_key: api.start.mock.calls[0][1],
    scanned_barcodes: ['A', 'A', 'unknown'],
  });
  expect(state().phase).toBe('OPEN');
});

test('rescan uses a new key and clears the batch without another preview', async () => {
  const { session, api, scan, state } = setup();
  api.finish.mockResolvedValueOnce(mismatch);
  await session.preview('receipt');
  await scan(['A', 'B', 'C']);
  expect(state().phase).toBe('MISMATCH');
  session.rescan();
  expect(state()).toMatchObject({ phase: 'LOADING', units: [] });
  await scan(['B', 'A', 'A']);
  expect(api.preview).toHaveBeenCalledTimes(1);
  expect(api.start.mock.calls[0][1]).not.toBe(api.start.mock.calls[1][1]);
  expect(state().phase).toBe('OPEN');
});

test('an expired receipt cannot be reused after a mismatch', async () => {
  jest.useFakeTimers();
  const { session, api, scan, state } = setup();
  api.finish.mockResolvedValueOnce(mismatch);
  await session.preview('receipt');
  await scan(['B']);
  jest.advanceTimersByTime(11000);
  session.rescan();
  expect(state().phase).toBe('IDLE');
});

test('cancel ignores late start responses, timeout discards the start key', async () => {
  const { session, api, state } = setup();
  await session.preview('receipt');
  session.add('A');
  api.start.mockRejectedValueOnce(Error('timeout'));
  await session.start();
  const starting = session.start();
  session.reset();
  await starting;
  expect(api.start.mock.calls[0][1]).not.toBe(api.start.mock.calls[1][1]);
  expect(state().phase).toBe('IDLE');
  expect(api.finish).not.toHaveBeenCalled();
});

test('refresh replays a lost finish after expiry and restores OPEN only once', async () => {
  jest.useFakeTimers();
  const { session, api, storage, scan, create } = setup();
  api.finish.mockRejectedValueOnce(Error('timeout'));
  await session.preview('receipt');
  await scan(['A', 'A']);
  const pending = storage.read();
  expect(pending).toMatchObject({
    state: 'PENDING',
    scanned_barcodes: ['A', 'A'],
  });
  expect(JSON.stringify(pending)).not.toContain('receipt');
  session.stop();
  jest.advanceTimersByTime(60000);
  const restored = create();
  await restored.restore();
  expect(api.finish.mock.calls[1][0]).toMatchObject(
    api.finish.mock.calls[0][0],
  );
  expect(restored.store.getState()).toMatchObject({
    phase: 'OPEN',
    restored: false,
  });
  expect(storage.read()).toEqual({ state: 'OPEN', attempt_id: 'first' });
  expect(storage.clear).not.toHaveBeenCalled();
  const next = create();
  await next.restore();
  expect(next.store.getState()).toMatchObject({
    phase: 'OPEN',
    restored: true,
  });
  expect(api.finish).toHaveBeenCalledTimes(2);
  next.reset();
  expect(storage.read()).toBeNull();
});

test('5xx retries identical finish and does not unlock the screen', async () => {
  jest.useFakeTimers();
  const { session, api, scan, state } = setup();
  api.finish.mockRejectedValueOnce(new ApiError(503));
  await session.preview('receipt');
  await scan(['A']);
  session.reset();
  expect(state().phase).toBe('VERIFYING');
  await jest.runOnlyPendingTimersAsync();
  expect(api.finish.mock.calls[1]).toEqual(api.finish.mock.calls[0]);
  expect(state().phase).toBe('OPEN');
});

test('mismatch restored from pending requires a new preview without cached QR', async () => {
  jest.useFakeTimers();
  const { session, api, scan, create } = setup();
  api.finish
    .mockRejectedValueOnce(Error('timeout'))
    .mockResolvedValueOnce(mismatch);
  await session.preview('receipt');
  await scan(['A']);
  session.stop();
  const restored = create();
  await restored.restore();
  expect(restored.store.getState().phase).toBe('MISMATCH');
  restored.rescan();
  expect(restored.store.getState().phase).toBe('IDLE');
});

test.each([400, 403, 409, 410, 422])(
  'HTTP %i clears the pending session',
  async (status) => {
    const { session, api, storage, scan, state } = setup();
    api.finish.mockRejectedValueOnce(new ApiError(status));
    await session.preview('receipt');
    await scan(['A']);
    expect(storage.read()).toBeNull();
    expect(state().phase).toBe('IDLE');
  },
);

test('storage failure blocks submission until the pending request is saved', async () => {
  jest.useFakeTimers();
  const { session, api, storage, scan, state } = setup();
  storage.save.mockImplementationOnce(() => {
    throw Error('quota');
  });
  await session.preview('receipt');
  await scan(['A']);
  expect(api.finish).not.toHaveBeenCalled();
  expect(state().phase).toBe('VERIFYING');
  await jest.runOnlyPendingTimersAsync();
  expect(api.finish).toHaveBeenCalledTimes(1);
});

test('expiry during an approved scan does not cancel finish', async () => {
  jest.useFakeTimers();
  const { session, api, state } = setup();
  await session.preview('receipt');
  session.add('A');
  await session.start();
  jest.advanceTimersByTime(11000);
  session.readUnit('1');
  await session.cleared('1');
  expect(api.finish).toHaveBeenCalledTimes(1);
  expect(state().phase).toBe('OPEN');
});

test('cancel on a paused conveyor clears the receipt and ignores late callbacks', async () => {
  const { session, api, state } = setup();
  await session.preview('receipt');
  session.add('A');
  session.edit('1', 'toggle-read-error');
  await session.start();
  session.readUnit('1');
  session.reset();
  session.readUnit('1', 'reposition');
  session.cleared('1');
  expect(state()).toMatchObject({ phase: 'IDLE' });
  expect(state()).not.toHaveProperty('receipt');
  expect(api.finish).not.toHaveBeenCalled();
});

test('an interrupted request cannot override a recovered session', async () => {
  const { session, api, storage, state } = setup();
  let resolveAttempt!: (result: typeof match) => void;
  api.finish.mockImplementationOnce(
    () =>
      new Promise((resolve) => {
        resolveAttempt = resolve;
      }),
  );
  await session.preview('receipt');
  session.add('A');
  await session.start();
  session.readUnit('1');
  const interrupted = session.cleared('1');
  await session.restore();
  resolveAttempt(mismatch);
  await interrupted;
  expect(state().phase).toBe('OPEN');
  expect(storage.read()).toEqual({ state: 'OPEN', attempt_id: 'first' });
});

test('repeated 503 pauses automatically and a manual retry keeps the exact scan', async () => {
  jest.useFakeTimers();
  const { session, api, state, storage, scan } = setup();
  api.finish.mockRejectedValue(new ApiError(503));
  await session.preview('receipt');
  await scan(['A', 'B', 'A']);
  await jest.advanceTimersByTimeAsync(60000);
  expect(api.finish).toHaveBeenCalledTimes(4);
  expect(jest.getTimerCount()).toBe(0);
  session.reset();
  expect(state().phase).toBe('RETRY_FINISH');
  expect(storage.read()).toMatchObject({ state: 'PENDING' });
  api.finish.mockResolvedValueOnce(match);
  await Promise.all([session.retryFinish(), session.retryFinish()]);
  expect(api.finish).toHaveBeenCalledTimes(5);
  for (const call of api.finish.mock.calls)
    expect(call).toEqual(api.finish.mock.calls[0]);
  expect(state().phase).toBe('OPEN');
});

test('wrong order keeps the gate closed; retry can still rescan with the same receipt', async () => {
  jest.useFakeTimers();
  const { session, api, state, scan } = setup();
  api.finish
    .mockResolvedValueOnce({ ...match, order: 'other' })
    .mockResolvedValueOnce(mismatch);
  await session.preview('receipt');
  await scan(['A']);
  expect(state().phase).toBe('RETRY_FINISH');
  expect(jest.getTimerCount()).toBe(0);
  await session.retryFinish();
  session.rescan();
  expect(state()).toMatchObject({ phase: 'LOADING', units: [] });
  expect(api.preview).toHaveBeenCalledTimes(1);
});

test('invalid JSON never causes a background submission loop', async () => {
  jest.useFakeTimers();
  const { session, api, state, scan, storage } = setup();
  api.finish.mockRejectedValueOnce(new SyntaxError());
  await session.preview('receipt');
  await scan(['A']);
  expect(state().phase).toBe('RETRY_FINISH');
  expect(jest.getTimerCount()).toBe(0);
  expect(storage.read()).toMatchObject({ state: 'PENDING' });
  await session.retryFinish();
  expect(state().phase).toBe('OPEN');
});
