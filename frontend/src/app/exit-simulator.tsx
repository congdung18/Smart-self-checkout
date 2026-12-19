import { Redirect } from 'expo-router';
import { config } from '@/lib/checkout';
import { ExitSimulator } from '@/features/exit-simulator/simulator';

export default function ExitSimulatorRoute() {
  return config.exitSimulator ? <ExitSimulator /> : <Redirect href="/" />;
}
