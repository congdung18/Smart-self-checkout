import { expect, jest, test } from '@jest/globals';
import { act, fireEvent, render } from '@testing-library/react-native';
import { createExitSession } from '@/lib/exit-session';
import { exitApi, InvalidExitResponse } from '@/lib/exit-api';
import { motionDurationMs } from './conveyor';
import { ExitSimulator } from './simulator';

jest.mock('@/lib/exit-openings', () => ({
  claimOpening: async (_attempt: string, save: () => boolean) => save(),
}));

// The first render loads native components lazily when Jest has no transform cache.
const initialRenderTimeoutMs = 30000;

test(
  'restored finish locks all controls',
  async () => {
    const randomId = jest.requireActual<{ randomUUID: () => string }>(
      'node:crypto',
    ).randomUUID;
    const pending = {
      state: 'PENDING' as const,
      order_id: 'order',
      idempotency_key: randomId(),
      scan_token: randomId(),
      scanned_barcodes: ['A', 'A'],
    };
    const storage = {
      read: () => pending,
      save: jest.fn<() => void>(),
      clear: jest.fn<() => void>(),
    };
    type FinishResult = Awaited<ReturnType<typeof exitApi.finish>>;
    const response = Promise.withResolvers<FinishResult>();
    const finish = jest.fn<typeof exitApi.finish>(() => response.promise);
    const session = createExitSession(
      { ...exitApi, finish },
      storage,
      randomId,
    );
    const screen = await render(
      <ExitSimulator createSession={() => session} />,
    );
    expect(screen.getByText('Đang đối chiếu hàng hóa…')).toBeTruthy();
    expect(screen.queryAllByRole('button')).toHaveLength(0);
    expect(screen.queryByLabelText('Mã vạch thủ công')).toBeNull();
    expect(finish).toHaveBeenCalledWith(pending);
    await act(async () => {
      response.resolve({
        matched: true,
        checkedAt: Date.now(),
        attempt: randomId(),
        order: 'order',
        rows: [],
      });
      await response.promise;
    });
    expect(screen.getByText('Cổng đã mở')).toBeTruthy();
    expect(finish).toHaveBeenCalledTimes(1);
    await screen.unmount();
  },
  initialRenderTimeoutMs,
);

test('restoring OPEN displays the saved receipt without resubmission', async () => {
  const storage = {
    read: () => ({ state: 'OPEN' as const, attempt_id: 'first' }),
    save: jest.fn<() => void>(),
    clear: jest.fn<() => void>(),
  };
  const finish = jest.fn<typeof exitApi.finish>();
  const session = createExitSession({ ...exitApi, finish }, storage, () =>
    String(1),
  );
  const screen = await render(<ExitSimulator createSession={() => session} />);
  expect(screen.getByText('Đã xác nhận qua cổng')).toBeTruthy();
  expect(screen.queryByText('Cổng đã mở')).toBeNull();
  expect(finish).not.toHaveBeenCalled();
  await screen.unmount();
});

test('a damaged response keeps the batch locked until a manual retry succeeds', async () => {
  const randomId = jest.requireActual<{ randomUUID: () => string }>(
    'node:crypto',
  ).randomUUID;
  const pending = {
    state: 'PENDING' as const,
    order_id: 'order',
    idempotency_key: randomId(),
    scan_token: randomId(),
    scanned_barcodes: ['A'],
  };
  const storage = {
    read: () => pending,
    save: jest.fn<() => void>(),
    clear: jest.fn<() => void>(),
  };
  const finish = jest
    .fn<typeof exitApi.finish>()
    .mockRejectedValueOnce(new InvalidExitResponse())
    .mockResolvedValueOnce({
      matched: true,
      checkedAt: Date.now(),
      attempt: randomId(),
      order: 'order',
      rows: [],
    });
  const session = createExitSession({ ...exitApi, finish }, storage, randomId);
  const screen = await render(<ExitSimulator createSession={() => session} />);
  expect(screen.getAllByRole('button')).toHaveLength(1);
  expect(screen.queryByText('Cổng đã mở')).toBeNull();
  await fireEvent.press(screen.getByText('Thử xác minh lại'));
  expect(finish.mock.calls[1]).toEqual(finish.mock.calls[0]);
  expect(screen.getByText('Cổng đã mở')).toBeTruthy();
  await screen.unmount();
});

test('catalog, manual entry and repositioning lead to a discrepancy and a clean rescan', async () => {
  jest.useFakeTimers();
  const randomId = jest.requireActual<{ randomUUID: () => string }>(
    'node:crypto',
  ).randomUUID;
  const storage = {
    read: () => null,
    save: jest.fn<() => void>(),
    clear: jest.fn<() => void>(),
  };
  const finish = jest.fn<typeof exitApi.finish>().mockResolvedValue({
    matched: false,
    checkedAt: Date.now(),
    attempt: randomId(),
    order: 'order',
    rows: [
      {
        barcode: 'B',
        name: null,
        expected: 0,
        scanned: 1,
        delta: 1,
        status: 'UNEXPECTED',
      },
    ],
  });
  const session = createExitSession(
    {
      serverTime: async () => Date.now(),
      preview: async () => ({
        serverTime: Date.now(),
        order: 'order',
        expires: Date.now() + 60000,
        maxItems: 1,
      }),
      products: async () => [{ name: 'Milk', barcode: 'A' }],
      start: async () => ({
        token: randomId(),
        startedAt: Date.now(),
        deadline: Date.now() + 60000,
        motionDeadlineMs: performance.now() + 60000,
        maxItems: 1,
      }),
      finish,
    },
    storage,
    randomId,
  );
  const screen = await render(<ExitSimulator createSession={() => session} />);
  try {
    const press = async (name: string) =>
      fireEvent.press(screen.getByLabelText(name));
    const move = async () =>
      act(async () => {
        await jest.advanceTimersByTimeAsync(1500);
      });
    await fireEvent.changeText(screen.getByLabelText('Exit QR'), 'receipt');
    await press('Xác thực mã');
    await press('Thêm Milk');
    expect(screen.getByLabelText('Thêm Milk')).toBeDisabled();
    expect(screen.getByLabelText('Mã vạch thủ công')).toBeDisabled();
    expect(screen.getByLabelText('Bắt đầu băng chuyền')).toBeEnabled();
    await press('Xóa món 1');
    expect(screen.getByLabelText('Thêm Milk')).toBeEnabled();
    await fireEvent.changeText(
      screen.getByLabelText('Mã vạch thủ công'),
      ' B ',
    );
    await press('Thêm');
    await press('Mô phỏng lỗi đọc món 1');
    await press('Bắt đầu băng chuyền');
    await move();
    expect(screen.getByText('Tạm dừng')).toBeTruthy();
    expect(finish).not.toHaveBeenCalled();
    await press('Đặt lại và quét tiếp');
    await move();
    expect(finish).toHaveBeenCalledTimes(1);
    expect(finish.mock.calls[0][0].scanned_barcodes).toEqual(['B']);
    expect(screen.getByText(/Chưa mua/)).toBeTruthy();
    await press('Quét lại hàng hóa');
    expect(screen.getByText('Băng chuyền · 0/1 món')).toBeTruthy();
    await press('Hủy phiên');
    expect(screen.getByLabelText('Exit QR')).toBeTruthy();
  } finally {
    await screen.unmount();
    jest.useRealTimers();
  }
});

test('a failed clock check keeps the manual barcode until a successful retry', async () => {
  jest.useFakeTimers();
  const now = Date.now();
  const serverTime = jest
    .fn<typeof exitApi.serverTime>()
    .mockRejectedValueOnce(Error('offline'))
    .mockResolvedValueOnce(now);
  const session = createExitSession(
    {
      ...exitApi,
      serverTime,
      preview: async () => ({
        serverTime: now,
        order: 'order',
        expires: now + 60000,
        maxItems: 1,
      }),
      products: async () => [],
    },
    { read: () => null, save: () => {}, clear: () => {} },
    () => 'unit',
  );
  const screen = await render(<ExitSimulator createSession={() => session} />);
  try {
    await fireEvent.changeText(screen.getByLabelText('Exit QR'), 'receipt');
    await fireEvent.press(screen.getByLabelText('Xác thực mã'));
    const input = () => screen.getByLabelText('Mã vạch thủ công');
    await fireEvent.changeText(input(), ' B ');
    jest.setSystemTime(now + 120000);
    await fireEvent.press(screen.getByLabelText('Thêm'));
    expect(serverTime).toHaveBeenCalledTimes(1);
    expect(session.store.getState()).toMatchObject({
      phase: 'LOADING',
      units: [],
    });
    expect(input().props.value).toBe(' B ');

    await fireEvent.press(screen.getByLabelText('Thêm'));
    expect(serverTime).toHaveBeenCalledTimes(2);
    expect(session.store.getState()).toMatchObject({
      units: [{ barcode: 'B' }],
    });
    expect(input().props.value).toBe('');
  } finally {
    await screen.unmount();
    jest.useRealTimers();
  }
});

test('150 items fit the same server window even if the wall clock changes', () => {
  jest.useFakeTimers();
  try {
    const windowMs = 120000;
    const simulate = (skew: number) => {
      const start = performance.now();
      const deadline = start + windowMs;
      for (let remaining = 150; remaining > 0; remaining--) {
        jest.setSystemTime(remaining > 75 ? windowMs + skew : windowMs - skew);
        for (const leaving of [false, true]) {
          const duration = motionDurationMs(deadline, remaining, leaving);
          expect(duration).toBeGreaterThan(0);
          jest.advanceTimersByTime(Math.ceil(duration));
        }
      }
      return performance.now() - start;
    };
    const elapsed = simulate(0);
    expect(elapsed).toBeLessThan(windowMs);
    expect(simulate(-windowMs)).toBe(elapsed);
    expect(simulate(windowMs)).toBe(elapsed);
    expect(motionDurationMs(performance.now() - 1, 1, true)).toBe(0);
  } finally {
    jest.useRealTimers();
  }
});
