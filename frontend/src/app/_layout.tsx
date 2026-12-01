import '@/global.css';
import { Stack } from 'expo-router';
import { PortalHost } from '@rn-primitives/portal';
import { StatusBar } from 'expo-status-bar';

export default function Layout() {
  return (
    <>
      <StatusBar style="light" />
      <Stack screenOptions={{ headerShown: false }} />
      <PortalHost />
    </>
  );
}
