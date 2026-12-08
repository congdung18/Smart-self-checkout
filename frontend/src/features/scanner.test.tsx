import { expect, jest, test } from '@jest/globals';
import { render } from '@testing-library/react-native';
import { CameraView } from 'expo-camera';
import { Platform } from 'react-native';
import { Scanner } from './scanner';

jest.mock('expo-camera', () => ({
  CameraView: jest.fn(() => null),
  useCameraPermissions: () => [{ granted: true }, jest.fn()],
}));
jest.mock('expo-audio', () => ({ useAudioPlayer: jest.fn() }));
jest.mock('expo-haptics', () => ({}));
jest.mock('lucide-react-native', () => ({ Barcode: () => null }));
jest.mock('@/lib/session', () => ({ useShop: () => false }));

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
