import { afterEach, expect, jest, test } from '@jest/globals';
import { ApiError } from './checkout';
import { exitApi, validBarcode } from './exit-api';
import { createExitSession } from './exit-session';
import type { exitStorage } from './exit-storage';

type Saved = ReturnType<typeof exitStorage.read>;
const randomId = jest.requireActual<{ randomUUID: () => string }>(
  'node:crypto',
).randomUUID;
const match = {
  matched: true,
  checkedAt: Date.now(),
  attempt: 'first',
  order: 'order',
  rows: [],
};
const mismatch = { ...match, matched: false };
function setup(maxItems = 10) {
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
  const serverNow = Date.now();
  const expires = serverNow + 10000;
  const api = {
    preview: jest.fn<typeof exitApi.preview>().mockResolvedValue({
      order: 'order',
      expires,
      serverTime: serverNow,
      maxItems,
    }),
    serverTime: jest.fn<typeof exitApi.serverTime>(),
    products: jest
      .fn<typeof exitApi.products>()
      .mockResolvedValue([{ barcode: 'A', name: 'Milk' }]),
    start: jest.fn<typeof exitApi.start>().mockResolvedValue({
      token: randomId(),
      startedAt: serverNow,
      deadline: serverNow + 30000,
      motionDeadlineMs: performance.now() + 30000,
      maxItems,
    }),
    finish: jest.fn<typeof exitApi.finish>().mockResolvedValue(match),
  };
  let serial = 0;
  const opened = new Set<string>();
  const claim = jest.fn(async (attempt: string, isCurrent: () => boolean) => {
    if (!isCurrent() || opened.has(attempt)) return false;
    opened.add(attempt);
    return true;
  });
  const create = () =>
    createExitSession(api, storage, () => String(++serial), claim);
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
  return { session, api, storage, create, state, scan, expires, claim };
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

test('add reports success only for a unit accepted by the active batch', async () => {
  jest.useFakeTimers();
  const { session, api, state, expires } = setup(1);
  await session.preview('receipt');
  expect(await session.add('receipt')).toBe(false);
  jest.setSystemTime(expires + 1000);
  const clock = Promise.withResolvers<number>();
  api.serverTime.mockReturnValueOnce(clock.promise);
  const pending = session.add('A');
  expect(await session.add('A')).toBe(false);
  session.reset();
  await session.preview('another receipt');
  clock.resolve(expires - 1000);
  expect(await pending).toBe(false);
  expect(state()).toMatchObject({ phase: 'LOADING', units: [] });
  expect(await session.add('B')).toBe(true);
  expect(await session.add('C')).toBe(false);
  expect(state()).toMatchObject({ units: [{ barcode: 'B' }] });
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

test('only the server can expire a QR, including on rescan with a fast client clock', async () => {
  jest.useFakeTimers();
  const { session, api, scan, state } = setup();
  jest.advanceTimersByTime(11000);
  api.finish.mockResolvedValueOnce(mismatch);
  await session.preview('receipt');
  await scan(['B']);
  session.rescan();
  expect(state().phase).toBe('LOADING');
  api.start.mockRejectedValueOnce(new ApiError(410, 'EXIT_QR_EXPIRED'));
  session.add('A');
  await session.start();
  expect(api.start).toHaveBeenCalledTimes(2);
  expect(state()).toMatchObject({
    phase: 'IDLE',
    message: expect.stringContaining('hết hạn'),
  });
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

test('a disabled simulator at start keeps the batch editable', async () => {
  const { session, api, state } = setup();
  await session.preview('receipt');
  session.add('A');
  api.start.mockRejectedValueOnce(new ApiError(404));
  await session.start();
  expect(state()).toMatchObject({
    phase: 'LOADING',
    units: [{ barcode: 'A' }],
  });
  await session.start();
  expect(state().phase).toBe('MOVING');
  expect(api.start.mock.calls[0][1]).not.toBe(api.start.mock.calls[1][1]);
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
    order_id: 'order',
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

test('404 preserves the pending scan and a wrong order after reload cannot open the gate', async () => {
  const { session, api, scan, storage, create, state } = setup();
  api.finish
    .mockRejectedValueOnce(new ApiError(404))
    .mockResolvedValueOnce({ ...match, order: 'other' });
  await session.preview('receipt');
  await scan(['A', 'B', 'A']);
  session.reset();
  expect(state().phase).toBe('RETRY_FINISH');
  const pending = storage.read();
  expect(pending).toMatchObject({ state: 'PENDING', order_id: 'order' });
  session.stop();
  const restored = create();
  await restored.restore();
  expect(restored.store.getState().phase).toBe('RETRY_FINISH');
  expect(storage.read()).toEqual(pending);
  await restored.retryFinish();
  expect(api.finish.mock.calls[2][0]).toMatchObject(
    api.finish.mock.calls[0][0],
  );
  expect(restored.store.getState().phase).toBe('OPEN');
});

test('rate limiting and a reduced limit after reload allow correction only for the original order', async () => {
  const { session, api, scan, storage, create, state } = setup(3);
  api.finish
    .mockRejectedValueOnce(new ApiError(429))
    .mockRejectedValueOnce(
      new ApiError(
        400,
        'INVALID_REQUEST',
        undefined,
        new Headers({ 'X-Exit-Max-Scan-Items': '2' }),
      ),
    );
  await session.preview('receipt');
  await scan(['A', 'B', 'A']);
  expect(state().phase).toBe('RETRY_FINISH');
  expect(storage.read()).toMatchObject({ state: 'PENDING' });
  session.stop();
  const restored = create();
  await restored.restore();
  expect(storage.read()).toBeNull();
  const preview = {
    order: 'order',
    expires: Date.now() + 10000,
    serverTime: Date.now(),
    maxItems: 2,
  };
  api.preview
    .mockResolvedValueOnce({ ...preview, order: 'other' })
    .mockResolvedValueOnce(preview);
  await restored.preview('wrong');
  expect(restored.store.getState().phase).toBe('IDLE');
  await restored.preview('receipt');
  const batch = restored.store.getState();
  if (batch.phase !== 'LOADING') throw Error('Expected editable batch');
  expect(batch.units.map((unit) => unit.barcode)).toEqual(['A', 'B', 'A']);
  await restored.start();
  expect(api.start).toHaveBeenCalledTimes(1);
  restored.edit(batch.units[1].id, 'remove');
  await restored.start();
  expect(api.start.mock.calls[1][1]).not.toBe(api.start.mock.calls[0][1]);
});

test('a foreign receipt is never scanned and the limit counts duplicate items', async () => {
  const { session, api, scan } = setup(2);
  const signature = randomId().replaceAll('-', '').slice(0, 16);
  await session.preview('receipt');
  await scan([
    '  EXIT|other|2026-01-01T00:00:00Z|' + signature + ' ',
    'A',
    'A',
    'B',
  ]);
  expect(api.finish.mock.calls[0][0].scanned_barcodes).toEqual(['A', 'A']);
});

test.each(['start', 'finish'])(
  'a lower limit on %s returns the original units for correction',
  async (phase) => {
    const { session, api, scan, state, storage } = setup(3);
    if (phase === 'start') {
      api.start.mockResolvedValueOnce({
        token: randomId(),
        startedAt: Date.now(),
        deadline: Date.now() + 30000,
        motionDeadlineMs: performance.now() + 30000,
        maxItems: 2,
      });
    } else {
      api.finish.mockRejectedValueOnce(
        new ApiError(
          400,
          'INVALID_REQUEST',
          undefined,
          new Headers({ 'X-Exit-Max-Scan-Items': '2' }),
        ),
      );
    }
    await session.preview('receipt');
    await scan(['A', 'B', 'A']);
    expect(state()).toMatchObject({
      phase: 'LOADING',
      receipt: { maxItems: 2 },
      units: [{ barcode: 'A' }, { barcode: 'B' }, { barcode: 'A' }],
    });
    expect(storage.read()).toBeNull();
    await session.start();
    expect(api.start).toHaveBeenCalledTimes(1);
    session.edit('2', 'remove');
    await scan([]);
    expect(api.finish.mock.calls.at(-1)?.[0].scanned_barcodes).toEqual([
      'A',
      'A',
    ]);
    expect(api.start.mock.calls[0][1]).not.toBe(api.start.mock.calls[1][1]);
    expect(state().phase).toBe('OPEN');
  },
);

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

test('refresh after mismatch binds rescans to the receipt until cancellation', async () => {
  const { session, api, scan, storage, create } = setup();
  api.finish.mockResolvedValueOnce(mismatch);
  await session.preview('receipt');
  await scan(['B']);
  session.stop();
  const restored = create();
  await restored.restore();
  const other = {
    order: 'other',
    expires: Date.now() + 10000,
    serverTime: Date.now(),
    maxItems: 2,
  };
  api.preview.mockResolvedValueOnce(other);
  await restored.preview('wrong');
  expect(restored.store.getState()).toMatchObject({
    phase: 'IDLE',
    resume: { order_id: 'order' },
  });
  expect(api.products).toHaveBeenCalledTimes(1);
  expect(storage.read()).toEqual({ state: 'RESCAN', order_id: 'order' });
  await restored.preview('receipt');
  expect(restored.store.getState()).toMatchObject({
    phase: 'LOADING',
    units: [],
  });
  await restored.restore();
  expect(restored.store.getState()).toMatchObject({
    resume: { order_id: 'order' },
  });
  expect(api.finish).toHaveBeenCalledTimes(1);
  restored.reset();
  expect(storage.read()).toBeNull();
  api.preview.mockResolvedValueOnce(other);
  await restored.preview('different receipt');
  expect(restored.store.getState()).toMatchObject({
    phase: 'LOADING',
    receipt: { order: 'other' },
  });
});

function delayScan(
  api: ReturnType<typeof setup>['api'],
  {
    requestMs = 0,
    startMs = 0,
    finishMs = 0,
  }: {
    requestMs?: number;
    startMs?: number;
    finishMs?: number;
  },
) {
  api.start.mockImplementationOnce(async () => {
    const sentAtMs = performance.now();
    jest.advanceTimersByTime(requestMs);
    const startedAt = Date.now();
    jest.advanceTimersByTime(startMs);
    return {
      token: randomId(),
      startedAt,
      deadline: startedAt + 30000,
      motionDeadlineMs: sentAtMs + 30000,
      maxItems: 10,
    };
  });
  api.finish.mockImplementationOnce(async () => {
    const checkedAt = Date.now();
    jest.advanceTimersByTime(finishMs);
    return { ...mismatch, checkedAt };
  });
}

test.each([
  { delay: { startMs: 3500 }, offsetMs: 500, repeat: false },
  { delay: { requestMs: 3500 }, offsetMs: -500, repeat: false },
  { delay: { finishMs: 3500 }, offsetMs: 500, repeat: false },
  { delay: { startMs: 3500, finishMs: 3500 }, offsetMs: 610, repeat: false },
  { delay: { startMs: 3500, finishMs: 3500 }, offsetMs: 500, repeat: true },
])(
  'rescan at expiry $offsetMs ms with delays $delay and repeat=$repeat',
  async ({ delay, offsetMs, repeat }) => {
    jest.useFakeTimers();
    const { session, api, storage, state, scan, expires } = setup();
    await session.preview('receipt');
    if (repeat) {
      api.finish.mockResolvedValueOnce({ ...mismatch, checkedAt: Date.now() });
      await scan(['B']);
      await session.rescan();
    }

    delayScan(api, delay);
    await scan(['B']);
    expect(state().phase).toBe('MISMATCH');
    jest.advanceTimersByTime(expires + offsetMs - Date.now());
    await session.rescan();

    const expected = offsetMs < 0 ? 'LOADING' : 'IDLE';
    expect(state().phase).toBe(expected);
    expect(api.preview).toHaveBeenCalledTimes(1);
    expect(api.start).toHaveBeenCalledTimes(repeat ? 2 : 1);
    expect(api.serverTime).not.toHaveBeenCalled();
    if (expected === 'IDLE') {
      expect(state()).toMatchObject({
        message: expect.stringContaining('hết hạn'),
      });
      expect(storage.read()).toBeNull();
    } else {
      expect(state()).toMatchObject({ units: [], receipt: { qr: 'receipt' } });
      expect(storage.read()).toEqual({ state: 'RESCAN', order_id: 'order' });
    }
  },
);

// One second each way on preview and start makes the expiry uncertain by
// one second in either direction. Finish adds no tighter upper bound.
async function nearExpiry(offsetMs: number) {
  jest.useFakeTimers();
  const fixture = setup();
  const { session, api, scan, expires } = fixture;
  const latency = 1000;
  api.preview.mockImplementationOnce(async () => {
    jest.advanceTimersByTime(latency);
    const serverTime = Date.now();
    jest.advanceTimersByTime(latency);
    return { order: 'order', expires, maxItems: 10, serverTime };
  });
  delayScan(api, { requestMs: latency, startMs: latency, finishMs: latency });
  await session.preview('receipt');
  await scan(['B']);
  jest.advanceTimersByTime(expires + offsetMs - Date.now());
  return fixture;
}

test.each([-500, 0, 610])(
  'an uncertain first rescan at expiry %i ms checks only the database clock',
  async (offsetMs) => {
    const { session, api, state, storage, expires } =
      await nearExpiry(offsetMs);
    api.serverTime.mockResolvedValueOnce(expires + offsetMs);
    jest.setSystemTime(Date.now() + 120000);
    await session.rescan();
    expect(api.serverTime).toHaveBeenCalledTimes(1);
    expect(api.preview).toHaveBeenCalledTimes(1);
    expect(api.products).toHaveBeenCalledTimes(1);
    expect(api.start).toHaveBeenCalledTimes(1);
    expect(api.finish).toHaveBeenCalledTimes(1);
    if (offsetMs < 0) {
      expect(state()).toMatchObject({
        phase: 'LOADING',
        units: [],
        receipt: { qr: 'receipt' },
      });
    } else {
      expect(state()).toMatchObject({
        phase: 'IDLE',
        message: expect.stringContaining('hết hạn'),
      });
      expect(storage.read()).toBeNull();
    }
  },
);

test('an unavailable clock keeps the mismatch retryable and never reloads the QR', async () => {
  const { session, api, state, storage } = await nearExpiry(-500);
  api.serverTime
    .mockRejectedValueOnce(new ApiError(503))
    .mockResolvedValueOnce(Date.now());
  await session.rescan();
  expect(state()).toMatchObject({
    phase: 'MISMATCH',
    message: expect.any(String),
  });
  expect(storage.read()).toEqual({ state: 'RESCAN', order_id: 'order' });
  await session.rescan();
  expect(state().phase).toBe('LOADING');
  expect(api.preview).toHaveBeenCalledTimes(1);
});

test('an old clock sample arriving across expiry cannot re-enable loading', async () => {
  const { session, api, state, storage, expires } = await nearExpiry(-500);
  api.serverTime.mockImplementationOnce(async () => {
    const sampled = Date.now();
    jest.advanceTimersByTime(800);
    return sampled;
  });
  await session.rescan();
  expect(state().phase).toBe('MISMATCH');
  api.serverTime.mockResolvedValueOnce(expires + 300);
  await session.rescan();
  expect(state().phase).toBe('IDLE');
  expect(storage.read()).toBeNull();
});

test('duplicate rescan and a late clock response after cancellation have no effect', async () => {
  const { session, api, state, storage } = await nearExpiry(-500);
  const pending = Promise.withResolvers<number>();
  api.serverTime.mockReturnValueOnce(pending.promise);
  const checking = session.rescan();
  await session.rescan();
  expect(api.serverTime).toHaveBeenCalledTimes(1);
  expect(state()).toMatchObject({ phase: 'MISMATCH', checkingExpiry: true });
  session.reset();
  pending.resolve(Date.now());
  await checking;
  expect(state().phase).toBe('IDLE');
  expect(storage.read()).toBeNull();
});

test('rescan ends at the server QR expiry even with a slow client clock', async () => {
  jest.useFakeTimers();
  const { session, api, scan, storage, state } = setup();
  api.finish.mockResolvedValueOnce(mismatch);
  await session.preview('receipt');
  await scan(['B']);
  expect(state().phase).toBe('MISMATCH');
  jest.setSystemTime(Date.now() - 120000);
  jest.advanceTimersByTime(10000);
  session.rescan();
  session.add('A');
  await session.start();
  expect(state()).toMatchObject({
    phase: 'IDLE',
    message: expect.stringContaining('hết hạn'),
  });
  expect(storage.read()).toBeNull();
  expect(api.preview).toHaveBeenCalledTimes(1);
  expect(api.start).toHaveBeenCalledTimes(1);
});

function receiptFor(order: string) {
  const signature = randomId().replaceAll('-', '').slice(0, 16);
  return ['EXIT', order, new Date().toISOString(), signature].join('|');
}

test.each([
  [409, 'EXIT_ALREADY_CONFIRMED'],
  [410, 'EXIT_QR_EXPIRED'],
] as const)(
  'restored rescan releases only the corresponding receipt on %i',
  async (status, code) => {
    const { session, api, scan, storage, create } = setup();
    const qr = receiptFor('order');
    api.finish.mockResolvedValueOnce(mismatch);
    await session.preview(qr);
    await scan(['B']);
    session.stop();
    const restored = create();
    await restored.restore();
    api.preview.mockRejectedValueOnce(new ApiError(status, code));
    await restored.preview(receiptFor('other'));
    expect(storage.read()).toEqual({ state: 'RESCAN', order_id: 'order' });
    expect(restored.store.getState()).toMatchObject({
      resume: { order_id: 'order' },
    });
    api.preview.mockRejectedValueOnce(new ApiError(status, code));
    await restored.preview(qr);
    expect(storage.read()).toBeNull();
    expect(restored.store.getState()).toMatchObject({
      phase: 'IDLE',
      resume: undefined,
    });
    api.preview.mockResolvedValueOnce({
      order: 'next',
      expires: Date.now() + 10000,
      serverTime: Date.now(),
      maxItems: 2,
    });
    await restored.preview(receiptFor('next'));
    expect(restored.store.getState()).toMatchObject({
      phase: 'LOADING',
      receipt: { order: 'next' },
    });
  },
);

test('unconfirmed errors and a late preview never clear a restored rescan', async () => {
  const { session, api, storage } = setup();
  const saved = { state: 'RESCAN' as const, order_id: 'order' };
  storage.save(saved);
  await session.restore();
  const qr = receiptFor('order');
  for (const error of [
    new ApiError(409, 'IDEMPOTENCY_CONFLICT'),
    new ApiError(410, 'SCAN_DEADLINE_EXCEEDED'),
    new ApiError(422, 'INVALID_EXIT_QR'),
    new ApiError(503),
  ]) {
    api.preview.mockRejectedValueOnce(error);
    await session.preview(qr);
    expect(storage.read()).toEqual(saved);
  }
  api.preview.mockRejectedValueOnce(new ApiError(410, 'EXIT_QR_EXPIRED'));
  const delayed = session.preview(qr);
  await session.restore();
  await delayed;
  expect(storage.read()).toEqual(saved);
  expect(storage.clear).not.toHaveBeenCalled();
});

test('finish retries keep the original QR expiry until rescan', async () => {
  jest.useFakeTimers();
  const { session, api, state, storage } = setup();
  api.finish
    .mockRejectedValueOnce(new ApiError(503))
    .mockResolvedValueOnce(mismatch);
  await session.preview('receipt');
  session.add('A');
  await session.start();
  jest.advanceTimersByTime(9000);
  session.readUnit('1');
  await session.cleared('1');
  expect(storage.read()).toMatchObject({ state: 'PENDING' });
  await jest.runOnlyPendingTimersAsync();
  expect(api.finish.mock.calls[1]).toEqual(api.finish.mock.calls[0]);
  expect(state().phase).toBe('MISMATCH');
  session.rescan();
  expect(state()).toMatchObject({
    phase: 'IDLE',
    message: expect.stringContaining('hết hạn'),
  });
  expect(storage.read()).toBeNull();
});

test('retry after a failed cancellation removes the old RESCAN instead of restoring it', async () => {
  const { session, storage, state } = setup();
  storage.save({ state: 'RESCAN', order_id: 'order' });
  await session.restore();
  storage.clear.mockImplementationOnce(() => {
    throw Error('temporary');
  });
  session.reset();
  expect(state().phase).toBe('BLOCKED');
  await session.restore();
  expect(storage.clear).toHaveBeenCalledTimes(2);
  expect(storage.read()).toBeNull();
  expect(state()).toMatchObject({ phase: 'IDLE', resume: undefined });
});

test('a newer storage entry survives a retry of an earlier removal', async () => {
  const { session, storage, state } = setup();
  storage.save({ state: 'RESCAN', order_id: 'order' });
  await session.restore();
  storage.clear.mockImplementationOnce(() => {
    throw Error('temporary');
  });
  session.reset();
  storage.save({ state: 'OPEN', attempt_id: 'new' });
  await session.restore();
  expect(state()).toMatchObject({
    phase: 'OPEN',
    attempt: 'new',
    restored: true,
  });
  expect(storage.clear).toHaveBeenCalledTimes(1);
});

test.each([false, true])(
  'the QR can expire while the catalog loads (restoring=%s)',
  async (restoring) => {
    jest.useFakeTimers();
    const { session, api, state, storage } = setup();
    if (restoring) {
      storage.save({ state: 'RESCAN', order_id: 'order' });
      await session.restore();
    }
    const catalog =
      Promise.withResolvers<Awaited<ReturnType<typeof api.products>>>();
    api.products.mockReturnValueOnce(catalog.promise);
    const loading = session.preview('receipt');
    await Promise.resolve();
    expect(api.products).toHaveBeenCalledTimes(1);
    jest.advanceTimersByTime(10000);
    catalog.resolve([]);
    await loading;
    expect(state()).toMatchObject({
      phase: 'IDLE',
      message: expect.stringContaining('hết hạn'),
      resume: undefined,
    });
    expect(storage.read()).toBeNull();
    expect(api.preview).toHaveBeenCalledTimes(1);
    expect(api.start).not.toHaveBeenCalled();
  },
);

test('a slow preview needs a clock check when the catalog arrives inside the expiry window', async () => {
  jest.useFakeTimers();
  const { session, api, state, expires } = setup();
  const serverTime = Date.now();
  api.preview.mockImplementationOnce(async () => {
    jest.advanceTimersByTime(10500);
    return { order: 'order', expires, serverTime, maxItems: 1 };
  });
  api.serverTime.mockResolvedValueOnce(expires + 500);
  await session.preview('receipt');
  expect(state()).toMatchObject({
    phase: 'IDLE',
    message: expect.stringContaining('hết hạn'),
  });
  expect(api.preview).toHaveBeenCalledTimes(1);
  expect(api.serverTime).toHaveBeenCalledTimes(1);
});

test.each(['add', 'edit', 'start', 'timer'])(
  'expiry blocks %s on the reloaded belt even when background timers were delayed',
  async (action) => {
    jest.useFakeTimers();
    const { session, api, scan, state, storage } = setup();
    api.finish.mockResolvedValueOnce(mismatch);
    await session.preview('receipt');
    await scan(['B']);
    await session.rescan();
    session.add('A');
    jest.advanceTimersByTime(10000);
    if (action === 'timer') session.checkLoading();
    if (action === 'add') await session.add('A');
    if (action === 'edit') await session.edit('3', 'remove');
    if (action === 'start') await session.start();
    expect(state()).toMatchObject({
      phase: 'IDLE',
      message: expect.stringContaining('hết hạn'),
    });
    expect(storage.read()).toBeNull();
    expect(api.start).toHaveBeenCalledTimes(1);
    expect(api.finish).toHaveBeenCalledTimes(1);
  },
);

test('the loading timer cannot cancel a scan already accepted by the server', async () => {
  jest.useFakeTimers();
  const { session, api, state } = setup();
  await session.preview('receipt');
  session.add('A');
  await session.start();
  jest.advanceTimersByTime(11000);
  session.checkLoading();
  session.readUnit('1');
  await session.cleared('1');
  expect(state().phase).toBe('OPEN');
  expect(api.finish).toHaveBeenCalledTimes(1);
});

test.each(['rescan', 'add', 'resume'])(
  'after sleep %s checks the server even when performance.now stopped',
  async (action) => {
    jest.useFakeTimers();
    const { session, api, state, expires, scan, storage } = setup();
    api.finish.mockResolvedValueOnce(mismatch);
    await session.preview('receipt');
    await scan(['B']);
    if (action !== 'rescan') await session.rescan();
    const previous = performance.now();
    jest.setSystemTime(expires + 1000);
    expect(performance.now()).toBe(previous);
    api.serverTime.mockResolvedValueOnce(expires + 1000);
    if (action === 'rescan') await session.rescan();
    if (action === 'resume') await session.checkLoading();
    if (action === 'add') await session.add('A');
    expect(state()).toMatchObject({
      phase: 'IDLE',
      message: expect.stringContaining('hết hạn'),
    });
    expect(storage.read()).toBeNull();
    expect(api.serverTime).toHaveBeenCalledTimes(1);
  },
);

test('moving the wall clock forward alone never expires a valid QR', async () => {
  jest.useFakeTimers();
  const { session, api, state, expires, scan } = setup();
  api.finish.mockResolvedValueOnce(mismatch);
  await session.preview('receipt');
  await scan(['B']);
  jest.setSystemTime(expires + 90000);
  api.serverTime
    .mockRejectedValueOnce(Error('offline'))
    .mockResolvedValueOnce(expires - 2000);
  await session.rescan();
  expect(state().phase).toBe('MISMATCH');
  await session.rescan();
  session.add('A');
  expect(state()).toMatchObject({
    phase: 'LOADING',
    units: [{ barcode: 'A' }],
  });
  expect(api.serverTime).toHaveBeenCalledTimes(2);
});

test('legacy preview accepts a valid receipt and uses the signed start time for expiry', async () => {
  jest.useFakeTimers();
  const { session, api, state, expires, scan, storage } = setup();
  api.preview.mockResolvedValueOnce({
    order: 'order',
    expires,
    serverTime: undefined,
    maxItems: 10,
  });
  api.finish.mockResolvedValueOnce(mismatch);
  jest.setSystemTime(expires + 120000);
  await session.preview('receipt');
  expect(state().phase).toBe('LOADING');
  await scan(['B']);
  expect(state().phase).toBe('MISMATCH');
  jest.advanceTimersByTime(10000);
  await session.rescan();
  expect(state()).toMatchObject({
    phase: 'IDLE',
    message: expect.stringContaining('hết hạn'),
  });
  expect(storage.read()).toBeNull();
  expect(api.serverTime).not.toHaveBeenCalled();
});

test('a copied PENDING may recover first but only one tab announces that attempt', async () => {
  const { session, api, storage, state, claim } = setup();
  const delayed = Promise.withResolvers<typeof match>();
  api.finish.mockReturnValueOnce(delayed.promise);
  await session.preview('receipt');
  session.add('A');
  await session.start();
  session.readUnit('1');
  const original = session.cleared('1');
  const copy = setup();
  copy.storage.save(storage.read()!);
  const replay = createExitSession(api, copy.storage, randomId, claim);
  await replay.restore();
  delayed.resolve(match);
  await original;
  expect(replay.store.getState()).toMatchObject({
    phase: 'OPEN',
    restored: false,
  });
  expect(state()).toMatchObject({ phase: 'OPEN', restored: true });
  expect(storage.read()).toEqual(copy.storage.read());
  expect(api.finish.mock.calls[1][0]).toMatchObject(
    api.finish.mock.calls[0][0],
  );
});

test('an abort after the claim read keeps PENDING for one announcement on refresh', async () => {
  const { session, state, api, storage, claim, scan, create } = setup();
  claim.mockImplementationOnce(async (_attempt, isCurrent) => {
    if (!isCurrent()) return false;
    throw Error('transaction aborted after read');
  });
  await session.preview('receipt');
  await scan(['A', 'A']);
  expect(state().phase).toBe('RETRY_FINISH');
  const [pending] = api.finish.mock.calls[0];
  expect(storage.read()).toEqual({ ...pending, state: 'PENDING' });
  expect(storage.save).toHaveBeenCalledTimes(1);

  const retry = create();
  await retry.restore();
  expect(api.finish.mock.calls[1][0]).toMatchObject(pending);
  expect(retry.store.getState()).toMatchObject({
    phase: 'OPEN',
    restored: false,
  });
  expect(storage.read()).toEqual({ state: 'OPEN', attempt_id: match.attempt });

  const restored = create();
  await restored.restore();
  expect(restored.store.getState()).toMatchObject({
    phase: 'OPEN',
    restored: true,
  });
  expect(api.finish).toHaveBeenCalledTimes(2);
});

test('a failed OPEN write after commit still announces once and safely replays PENDING', async () => {
  const { session, state, storage, api, scan, create } = setup();
  api.finish.mockImplementationOnce(async () => {
    storage.save.mockImplementationOnce(() => {
      throw Error('session storage unavailable');
    });
    return match;
  });
  await session.preview('receipt');
  await scan(['A']);
  expect(state()).toMatchObject({ phase: 'OPEN', restored: false });
  expect(storage.read()?.state).toBe('PENDING');
  const replay = create();
  await replay.restore();
  expect(replay.store.getState()).toMatchObject({
    phase: 'OPEN',
    restored: true,
  });
  expect(storage.read()).toEqual({ state: 'OPEN', attempt_id: match.attempt });
});

test('a failed shared claim leaves the original finish retryable', async () => {
  const { session, state, api, storage, claim, scan } = setup();
  claim.mockRejectedValueOnce(Error('temporarily unavailable'));
  await session.preview('receipt');
  await scan(['A']);
  expect(state().phase).toBe('RETRY_FINISH');
  expect(storage.read()?.state).toBe('PENDING');
  await session.retryFinish();
  expect(state()).toMatchObject({ phase: 'OPEN', restored: false });
  expect(api.finish.mock.calls[0]).toEqual(api.finish.mock.calls[1]);
});

test.each([
  [409, 'EXIT_ALREADY_CONFIRMED'],
  [410, 'EXIT_QR_EXPIRED'],
] as const)(
  'the server can terminate a cached rescan with %i',
  async (status, code) => {
    const { session, api, state, scan, storage } = setup();
    const checkRescan = jest
      .fn<() => Promise<number>>()
      .mockRejectedValueOnce(
        new ApiError(
          status,
          undefined,
          undefined,
          new Headers({ 'X-Exit-Error': code }),
        ),
      );
    api.finish.mockResolvedValueOnce({ ...mismatch, checkRescan });
    await session.preview('receipt');
    await scan(['B']);
    await session.rescan();
    expect(state().phase).toBe('IDLE');
    expect(storage.read()).toBeNull();
    expect(checkRescan).toHaveBeenCalledTimes(1);
    expect(api.preview).toHaveBeenCalledTimes(1);
    expect(api.start).toHaveBeenCalledTimes(1);
  },
);

test('a failed eligibility check keeps the receipt until retry, including an unverified 409', async () => {
  const { session, api, state, scan, storage } = setup();
  const checkRescan = jest
    .fn<() => Promise<number>>()
    .mockRejectedValueOnce(new ApiError(503))
    .mockRejectedValueOnce(new ApiError(409))
    .mockImplementationOnce(async () => Date.now());
  api.finish.mockResolvedValueOnce({ ...mismatch, checkRescan });
  await session.preview('receipt');
  await scan(['B']);
  for (let i = 0; i < 2; i++) {
    await session.rescan();
    expect(state().phase).toBe('MISMATCH');
    expect(storage.read()).toEqual({ state: 'RESCAN', order_id: 'order' });
  }
  await session.rescan();
  expect(state()).toMatchObject({ phase: 'LOADING', units: [] });
  expect(api.preview).toHaveBeenCalledTimes(1);
});

test.each([false, true])(
  'lost mismatch followed by another checkout cannot reload the order (refresh=%s)',
  async (reload) => {
    jest.useFakeTimers();
    const { session, api, scan, storage, create } = setup();
    const checkRescan = jest
      .fn<() => Promise<number>>()
      .mockRejectedValueOnce(
        new ApiError(
          409,
          undefined,
          undefined,
          new Headers({ 'X-Exit-Error': 'EXIT_ALREADY_CONFIRMED' }),
        ),
      );
    api.finish
      .mockRejectedValueOnce(Error('lost reply'))
      .mockResolvedValueOnce({ ...mismatch, checkRescan });
    await session.preview('receipt');
    await scan(['B']);
    expect(storage.read()?.state).toBe('PENDING');
    const active = reload ? create() : session;
    if (reload) {
      session.stop();
      await active.restore();
    } else await jest.runOnlyPendingTimersAsync();
    expect(api.finish.mock.calls[1][0]).toMatchObject(
      api.finish.mock.calls[0][0],
    );
    expect(active.store.getState().phase).toBe('MISMATCH');
    await active.rescan();
    expect(active.store.getState()).toMatchObject({
      phase: 'IDLE',
      resume: undefined,
      message: expect.stringContaining('đã qua cổng'),
    });
    expect(storage.read()).toBeNull();
    expect(api.preview).toHaveBeenCalledTimes(1);
    expect(api.finish).toHaveBeenCalledTimes(2);
  },
);

test('valid recovered mismatch still asks for its own receipt after a status check', async () => {
  const { session, api, scan, create, storage } = setup();
  const checkRescan = jest
    .fn<() => Promise<number>>()
    .mockResolvedValue(Date.now());
  api.finish
    .mockRejectedValueOnce(new ApiError(404))
    .mockResolvedValueOnce({ ...mismatch, checkRescan });
  await session.preview('receipt');
  await scan(['B']);
  session.stop();
  const restored = create();
  await restored.restore();
  await restored.rescan();
  expect(checkRescan).toHaveBeenCalledTimes(1);
  expect(restored.store.getState()).toMatchObject({
    phase: 'IDLE',
    resume: { order_id: 'order' },
  });
  expect(storage.read()).toEqual({ state: 'RESCAN', order_id: 'order' });
});
