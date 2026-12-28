import { expect, jest, test } from '@jest/globals';
import { fireEvent, render } from '@testing-library/react-native';
import { edit, useShop } from '@/lib/session';
import { CameraView } from 'expo-camera';
import { Platform } from 'react-native';
import { Scanner } from './scanner';

jest.mock('expo-camera', () => ({
  CameraView: jest.fn(() => null),
  useCameraPermissions: () => [{ granted: true }, jest.fn()],
}));
jest.mock('expo-audio', () => ({
  useAudioPlayer: () => ({ seekTo: async () => {}, play: jest.fn() }),
}));
jest.mock('expo-haptics', () => ({
  NotificationFeedbackType: { Success: 'success' },
  notificationAsync: async () => {},
}));
jest.mock('lucide-react-native', () => ({ Barcode: () => null }));
jest.mock('@/lib/session', () => ({
  useShop: Object.assign(() => false, {
    setState: jest.fn(),
    getState: () => ({
      busy: false,
      session: { cart: { items: [{ barcode: '001', name: 'Sữa' }], total_amount: 5000 } },
    }),
  }),
  edit: jest.fn(),
  run: (action: () => Promise<void>) => action().catch(() => {}),
}));

test('a failed manual retry clears success without resuming the camera', async () => {
  const screen = await render(<Scanner close={jest.fn()} />);
  const input = screen.getByLabelText('Mã vạch');
  await fireEvent.changeText(input, '001');
  await fireEvent.press(screen.getByText('Thêm vào giỏ'));
  expect(screen.getByText(/Đã thêm Sữa/)).toBeTruthy();
  jest.mocked(edit).mockRejectedValueOnce(Error('Không tìm thấy sản phẩm'));
  await fireEvent.changeText(input, '999');
  await fireEvent.press(screen.getByText('Thêm vào giỏ'));
  expect(edit).toHaveBeenLastCalledWith('999');
  expect(screen.queryByText(/Đã thêm/)).toBeNull();
  expect(jest.mocked(CameraView).mock.calls.at(-1)?.[0].onBarcodeScanned).toBeUndefined();
  await fireEvent.press(screen.getByText('Quét sản phẩm tiếp theo'));
  expect(jest.mocked(CameraView).mock.calls.at(-1)?.[0].onBarcodeScanned).toBeDefined();
  await fireEvent.press(screen.getByText('Xem giỏ hàng'));
  expect(useShop.setState).toHaveBeenCalledWith({ error: '' });
});

test.each(['web', 'android'] as const)('configures barcode scanning on %s', async (os) => {
  const platform = jest.replaceProperty(Platform, 'OS', os);
  try {
    const screen = await render(<Scanner close={jest.fn()} />);
    expect(jest.mocked(CameraView).mock.calls.at(-1)?.[0]).toMatchObject({
      barcodeScannerSettings: os === 'web' ? { barcodeTypes: ['ean8', 'ean13'] } : undefined,
      onBarcodeScanned: expect.any(Function),
    });
    expect(screen.getByLabelText('Mã vạch')).toBeTruthy();
    await screen.unmount();
  } finally {
    platform.restore();
  }
});
