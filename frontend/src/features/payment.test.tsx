import { expect, jest, test } from '@jest/globals';
import { render } from '@testing-library/react-native';
import { Payment } from './payment';
import { config } from '@/lib/checkout';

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
          expires_at: new Date().toISOString(),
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
    await screen.unmount();
  } finally {
    config.demo = previousDemo;
  }
});
