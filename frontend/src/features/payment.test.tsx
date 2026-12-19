import { expect, jest, test } from '@jest/globals';
import { act, render } from '@testing-library/react-native';
import { Payment } from './payment';
import { config } from '@/lib/checkout';
import { refresh, run } from '@/lib/session';

jest.mock('lucide-react-native', () => ({ CircleAlert: () => null }));
jest.mock('@/lib/session', () => ({
  finish: jest.fn(),
  refresh: jest.fn(),
  run: jest.fn(),
  updatePayment: jest.fn(),
}));
test('expired payment offers a return to the cart', async () => {
  const order = {
    order_id: 'order',
    total_amount: 10000,
    expires_at: new Date().toISOString(),
    vietqr: { qr_url: '', deep_link: '' },
  };
  const screen = await render(
    <Payment order={order} payment={{ status: 'EXPIRED' }} busy={false} />,
  );
  expect(screen.getByText('Trở lại giỏ hàng')).toBeTruthy();
  expect(screen.queryByText('Mở ứng dụng ngân hàng')).toBeNull();
});

test('demo checkout skips the external VietQR image and offers simulated payment', async () => {
  const previousDemo = config.demo;
  config.demo = true;
  try {
    const screen = await render(
      <Payment
        order={{
          order_id: 'order',
          total_amount: 10000,
          expires_at: new Date(Date.now() + 60_000).toISOString(),
          vietqr: {
            qr_url: 'https://example.invalid/qr',
            deep_link: 'vietqr://pay',
          },
        }}
        payment={{ status: 'PENDING' }}
        busy={false}
      />,
    );
    expect(screen.getByText('Mô phỏng thanh toán')).toBeTruthy();
    expect(screen.queryByLabelText('Mã VietQR thanh toán')).toBeNull();
    expect(screen.queryByText('Mở ứng dụng ngân hàng')).toBeNull();
    expect(refresh).toHaveBeenCalledTimes(1);
    expect(run).not.toHaveBeenCalled();
    await screen.unmount();
  } finally {
    config.demo = previousDemo;
  }
});

test('hides VietQR at zero and keeps checking until the backend confirms payment', async () => {
  jest.useFakeTimers();
  const previousDemo = config.demo;
  config.demo = false;
  try {
    const order = {
      order_id: 'order',
      total_amount: 10000,
      expires_at: new Date(Date.now() + 1000).toISOString(),
      vietqr: { qr_url: 'https://example.invalid/qr', deep_link: 'https://example.invalid/pay' },
    };
    const screen = await render(
      <Payment order={order} payment={{ status: 'PENDING' }} busy={false} />,
    );
    expect(screen.getByLabelText('Mã VietQR thanh toán')).toBeTruthy();
    await act(async () => { jest.advanceTimersByTime(config.pollMs); });
    expect(screen.queryByLabelText('Mã VietQR thanh toán')).toBeNull();
    expect(screen.getByRole('button', { name: 'Mở ứng dụng ngân hàng', disabled: true })).toBeTruthy();
    expect(screen.getByText('Đang xác nhận trạng thái đơn…')).toBeTruthy();
    await screen.rerender(
      <Payment
        order={order}
        payment={{ status: 'PAID', receipt: { exit_qr_payload: 'receipt' } }}
        busy={false}
      />,
    );
    expect(screen.getByText('Thanh toán thành công')).toBeTruthy();
    await screen.unmount();
  } finally {
    config.demo = previousDemo;
    jest.useRealTimers();
  }
});

test('receipt copy is gated independently of demo payment', async () => {
  const enabled = config.exitSimulator;
  const receipt = () => (
    <Payment
      order={{ order_id: 'order' }}
      payment={{ status: 'PAID', receipt: { exit_qr_payload: 'receipt' } }}
      busy={false}
    />
  );
  try {
    config.exitSimulator = false;
    const screen = await render(receipt());
    expect(screen.queryByText('Sao chép Exit QR')).toBeNull();
    config.exitSimulator = true;
    await screen.rerender(receipt());
    expect(screen.getByText('Sao chép Exit QR')).toBeTruthy();
    await screen.unmount();
  } finally {
    config.exitSimulator = enabled;
  }
});
