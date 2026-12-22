import { useEffect, useState } from 'react';
import { Image, View } from 'react-native';
import * as Linking from 'expo-linking';
import QRCode from 'react-native-qrcode-svg';
import { CircleAlert } from 'lucide-react-native';
import { Alert, AlertDescription } from '@/components/ui/alert';
import { Badge } from '@/components/ui/badge';
import { Card } from '@/components/ui/card';
import { Text } from '@/components/ui/text';
import {
  bankLinkAllowed,
  config,
  type Order,
  type Status,
} from '@/lib/checkout';
import { finish, refresh, run, updatePayment } from '@/lib/session';
import { Action, money } from './controls';

function CopyExitQR({ payload }: { payload: string }) {
  const [notice, setNotice] = useState('');
  async function copy() {
    try {
      await navigator.clipboard.writeText(payload);
      setNotice('Đã sao chép. Dán mã vào tab kiểm tra hàng hóa.');
    } catch {
      setNotice(
        'Không thể sao chép. Hãy cho phép truy cập bộ nhớ tạm trên HTTPS hoặc localhost.',
      );
    }
  }
  return (
    <>
      <Action subtle title="Sao chép Exit QR" onPress={() => void copy()} />
      {!!notice && <Text accessibilityLiveRegion="polite">{notice}</Text>}
    </>
  );
}

export function Payment({
  order,
  payment,
  busy,
}: {
  order: Order | Pick<Order, 'order_id'>;
  payment: Status;
  busy: boolean;
}) {
  const [now, setNow] = useState(Date.now);
  const [bankError, setBankError] = useState('');
  const pending = payment.status === 'PENDING',
    paid = payment.status === 'PAID';
  const demo = __DEV__ && config.demo;
  useEffect(() => {
    if (!pending) return;
    void refresh();
    const poll = setInterval(() => void refresh(), config.pollMs);
    const clock = setInterval(() => setNow(Date.now()), 1000);
    return () => {
      clearInterval(poll);
      clearInterval(clock);
    };
  }, [pending, order.order_id]);
  const details = 'vietqr' in order ? order : undefined;
  const expiresAt = details ? Date.parse(details.expires_at) : 0;
  const seconds = Math.max(0, Math.ceil((expiresAt - now) / 1000));
  const canPay = pending && seconds > 0;
  async function openBank() {
    if (!pending || !details || Date.now() >= expiresAt) return;
    try {
      if (!bankLinkAllowed(details.vietqr.deep_link)) throw Error();
      await Linking.openURL(details.vietqr.deep_link);
      setBankError('');
    } catch {
      setBankError(
        'Không mở được ứng dụng ngân hàng. Bạn có thể thanh toán bằng mã VietQR.',
      );
    }
  }
  return (
    <View className="gap-5">
      <Text variant="h3">
        {pending
          ? 'Thanh toán VietQR'
          : paid
            ? 'Thanh toán thành công'
            : payment.status === 'EXPIRED'
              ? 'Phiên thanh toán đã hết hạn'
              : 'Đã hủy thanh toán'}
      </Text>
      <Card className="items-center gap-4 p-5">
        <Text variant="muted">{order.order_id}</Text>
        {details && (
          <Text className="text-3xl font-bold text-primary">
            {money(details.total_amount)}
          </Text>
        )}
        {pending && (
          <>
            {canPay && details && (
              demo ? (
                <Text variant="muted">Chế độ mô phỏng</Text>
              ) : (
                <Image
                  accessibilityLabel="Mã VietQR thanh toán"
                  resizeMode="contain"
                  source={{ uri: details.vietqr.qr_url }}
                  style={{ width: '100%', height: 224 }}
                />
              )
            )}
            <Badge variant="secondary" className="max-w-full px-3 py-1.5">
              <Text>
                {seconds
                  ? 'Còn ' +
                    Math.floor(seconds / 60) +
                    ':' +
                    String(seconds % 60).padStart(2, '0')
                  : 'Đang xác nhận trạng thái đơn…'}
              </Text>
            </Badge>
          </>
        )}
        {paid && (
          <>
            <QRCode
              value={payment.receipt.exit_qr_payload}
              size={200}
              quietZone={12}
            />
            <Text>Xuất trình mã này tại cổng ra.</Text>
            {config.exitSimulator && (
              <CopyExitQR payload={payment.receipt.exit_qr_payload} />
            )}
          </>
        )}
      </Card>
      {pending ? (
        <>
          {details && (
            demo ? (
              <Action
                highlight
                title="Mô phỏng thanh toán"
                disabled={busy || !canPay}
                onPress={() => void run(() => updatePayment('pay'))}
              />
            ) : (
              <Action
                highlight
                title="Mở ứng dụng ngân hàng"
                disabled={busy || !canPay}
                onPress={() => void openBank()}
              />
            )
          )}
          {canPay && !!bankError && (
            <Alert icon={CircleAlert} variant="destructive">
              <AlertDescription>{bankError}</AlertDescription>
            </Alert>
          )}
          <Action
            subtle
            title="Hủy thanh toán"
            disabled={busy}
            onPress={() => void run(() => updatePayment('cancel'))}
          />
        </>
      ) : (
        <>
          <Action
            title={paid ? 'Hoàn tất' : 'Trở lại giỏ hàng'}
            disabled={busy}
            onPress={() => void run(finish)}
          />
          {!paid && (
            <Action
              subtle
              title="Bắt đầu với giỏ trống"
              disabled={busy}
              onPress={() => void run(() => finish(false))}
            />
          )}
        </>
      )}
    </View>
  );
}
