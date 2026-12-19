import { expect, jest, test } from '@jest/globals';
import { render } from '@testing-library/react-native';
import { createExitSession } from '@/lib/exit-session';
import { exitApi } from '@/lib/exit-api';
import { ExitSimulator } from './simulator';

test('a pending finish restored on mount has no edit, restart or cancel controls', async () => {
  const randomId = jest.requireActual<{ randomUUID: () => string }>(
    'node:crypto',
  ).randomUUID;
  const pending = {
    state: 'PENDING' as const,
    idempotency_key: randomId(),
    scan_token: randomId(),
    scanned_barcodes: ['A', 'A'],
  };
  const storage = {
    read: () => pending,
    save: jest.fn<() => void>(),
    clear: jest.fn<() => void>(),
  };
  const finish = jest.fn<typeof exitApi.finish>(() => new Promise(() => {}));
  const session = createExitSession({ ...exitApi, finish }, storage, randomId);
  const screen = await render(<ExitSimulator createSession={() => session} />);
  expect(screen.getByText('Đang đối chiếu hàng hóa…')).toBeTruthy();
  expect(screen.queryAllByRole('button')).toHaveLength(0);
  expect(screen.queryByLabelText('Mã vạch thủ công')).toBeNull();
  expect(finish).toHaveBeenCalledWith(pending);
  await screen.unmount();
});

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
