import { useRef, useState } from 'react';
import { AppState, Platform, View } from 'react-native';
import { CameraView, useCameraPermissions, type BarcodeSettings } from 'expo-camera';
import { useAudioPlayer } from 'expo-audio';
import * as Haptics from 'expo-haptics';
import { Barcode } from 'lucide-react-native';
import { Input } from '@/components/ui/input';
import { Text } from '@/components/ui/text';
import { acceptScan, barcodeMaxLength } from '@/lib/checkout';
import { edit, run, useShop } from '@/lib/session';
import { Action, money } from './controls';

const webBarcodeSettings: BarcodeSettings = { barcodeTypes: ['ean8', 'ean13'] };

export function Scanner({ close }: { close: () => void }) {
  const [permission, ask] = useCameraPermissions();
  const [code, setCode] = useState('');
  const [notice, setNotice] = useState('');
  const [cameraPaused, setCameraPaused] = useState(false);
  const [cameraError, setCameraError] = useState(false);
  const player = useAudioPlayer(require('../../assets/scan.wav'));
  const previous = useRef({ code: '', time: 0 });
  const busy = useShop((s) => s.busy);
  function scan(raw: string) {
    const value = raw.trim(),
      time = Date.now();
    if (
      AppState.currentState === 'background' ||
      useShop.getState().busy ||
      !acceptScan(previous.current, value, time)
    )
      return;
    previous.current = { code: value, time };
    setNotice('');
    void run(async () => {
      await edit(value);
      const cart = useShop.getState().session?.cart;
      if (!cart) return;
      const item = cart.items.find((entry) => entry.barcode === value);
      setCode('');
      setCameraPaused(true);
      setNotice(
        'Đã thêm ' +
          (item?.name ?? value) +
          ' · Tổng ' +
          money(cart.total_amount),
      );
      void Haptics.notificationAsync(
        Haptics.NotificationFeedbackType.Success,
      ).catch(() => {});
      void player
        .seekTo(0)
        .then(() => player.play())
        .catch(() => {});
    });
  }
  return (
    <View className="gap-4">
      <View className="h-64 overflow-hidden rounded-2xl bg-primary items-center justify-center">
        {permission?.granted && !cameraError ? (
          <CameraView
            style={{ width: '100%', height: '100%' }}
            facing="back"
            barcodeScannerSettings={Platform.OS === 'web' ? webBarcodeSettings : undefined}
            onMountError={() => setCameraError(true)}
            onBarcodeScanned={cameraPaused ? undefined : ({ data }) => scan(data)}
          />
        ) : (
          <View className="items-center gap-4 p-5">
            <Barcode color="white" size={48} />
            <Text className="text-center text-white">
              {cameraError || permission?.canAskAgain === false
                ? 'Camera chưa sẵn sàng. Bạn có thể nhập mã bên dưới.'
                : 'Cho phép dùng camera để quét sản phẩm.'}
            </Text>
            {!permission?.granted && permission?.canAskAgain !== false && (
              <Action
                subtle
                title="Cho phép camera"
                onPress={() =>
                  void run(async () => {
                    await ask();
                  })
                }
              />
            )}
          </View>
        )}
      </View>
      <Text variant="large">Nhập mã vạch</Text>
      <Input
        accessibilityLabel="Mã vạch"
        value={code}
        maxLength={barcodeMaxLength}
        placeholder="Mã trên bao bì"
        onChangeText={setCode}
        onSubmitEditing={() => scan(code)}
      />
      <Action
        title="Thêm vào giỏ"
        disabled={busy || !code.trim()}
        onPress={() => scan(code)}
      />
      {!!notice && <Text accessibilityLiveRegion="polite">{notice}</Text>}
      {cameraPaused && (
        <Action
          title="Quét sản phẩm tiếp theo"
          onPress={() => {
            setNotice('');
            setCameraPaused(false);
          }}
        />
      )}
      <Action
        subtle
        title="Xem giỏ hàng"
        disabled={busy}
        onPress={() => {
          useShop.setState({ error: '' });
          close();
        }}
      />
    </View>
  );
}
