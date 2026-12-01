import { expect, jest, test } from '@jest/globals';
import { render } from '@testing-library/react-native';
import { Payment } from './payment';

jest.mock('lucide-react-native', () => ({ CircleAlert: () => null }));
jest.mock('@/lib/session', () => ({
  finish: jest.fn(),
  refresh: jest.fn(),
  run: jest.fn(),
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
