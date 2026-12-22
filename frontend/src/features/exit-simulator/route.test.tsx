import { expect, jest, test } from '@jest/globals';
import { render } from '@testing-library/react-native';
import { Redirect } from 'expo-router';
import ExitSimulatorRoute from '@/app/exit-simulator';
import { config } from '@/lib/checkout';
import { ExitSimulator } from './simulator';

jest.mock('expo-router', () => ({ Redirect: jest.fn(() => null) }));
jest.mock('./simulator', () => ({ ExitSimulator: jest.fn(() => null) }));

test('a disabled simulator redirects without mounting or restoring a scan', async () => {
  const flag = jest.replaceProperty(config, 'exitSimulator', false);
  try {
    const screen = await render(<ExitSimulatorRoute />);
    expect(jest.mocked(Redirect).mock.calls[0][0]).toMatchObject({ href: '/' });
    expect(ExitSimulator).not.toHaveBeenCalled();
    flag.replaceValue(true);
    await screen.rerender(<ExitSimulatorRoute />);
    expect(ExitSimulator).toHaveBeenCalledTimes(1);
    await screen.unmount();
  } finally {
    flag.restore();
  }
});
