import { useEffect, useState } from 'react';
import { ActivityIndicator, ScrollView, View } from 'react-native';
import { useStore } from 'zustand';
import { Card } from '@/components/ui/card';
import { Input } from '@/components/ui/input';
import { Text } from '@/components/ui/text';
import { statusLabels, type Comparison } from '@/lib/exit-api';
import { createExitSession, type ExitSession } from '@/lib/exit-session';
import { Action } from '../controls';
import { BatchEditor } from './batch-editor';
import { Conveyor } from './conveyor';

function ReceiptInput({ session }: { session: ExitSession }) {
  const [qr, setQr] = useState('');
  const submit = () => void session.preview(qr);
  return (
    <>
      <Text variant="h3">Xác thực mã ra cổng</Text>
      <Text variant="muted">
        Sao chép Exit QR từ hóa đơn đã thanh toán ở tab mua hàng rồi dán vào
        đây.
      </Text>
      <Input
        className="h-12"
        autoComplete="off"
        autoCorrect={false}
        autoCapitalize="none"
        accessibilityLabel="Exit QR"
        placeholder="Dán Exit QR"
        value={qr}
        onChangeText={setQr}
        onSubmitEditing={submit}
      />
      <Action title="Xác thực mã" disabled={!qr.trim()} onPress={submit} />
    </>
  );
}

function Differences({
  rows,
  checkingExpiry,
  session,
}: {
  rows: Comparison[];
  checkingExpiry?: boolean;
  session: ExitSession;
}) {
  return (
    <>
      <Text variant="h3" className="text-destructive">
        Hàng hóa chưa khớp · Cổng đóng
      </Text>
      <Text>Điều chỉnh hàng hóa rồi quét lại toàn bộ các món.</Text>
      <View className="flex-row flex-wrap gap-3">
        <Action
          title={checkingExpiry ? 'Đang kiểm tra hạn mã…' : 'Quét lại hàng hóa'}
          disabled={checkingExpiry}
          onPress={session.rescan}
        />
        <Action subtle title="Hủy phiên" onPress={session.reset} />
      </View>
      {rows.map((row) => (
        <View key={row.barcode} className="gap-1 border-t border-border pt-3">
          <Text className="font-semibold">
            {row.name ?? 'Không có trong danh mục'} · {row.barcode}
          </Text>
          <Text
            className={
              row.status === 'MATCH' ? 'text-primary' : 'text-destructive'
            }
          >
            Đã mua {row.expected} · Đã quét {row.scanned} · Chênh lệch{' '}
            {row.delta > 0 ? '+' : ''}
            {row.delta} · {statusLabels[row.status]}
          </Text>
        </View>
      ))}
    </>
  );
}

export function ExitSimulator({
  createSession = createExitSession,
}: {
  createSession?: () => ExitSession;
}) {
  const [session] = useState(createSession);
  const state = useStore(session.store);
  useEffect(() => {
    void session.restore();
    return session.stop;
  }, [session]);
  const phase = state.phase;
  const cancellable =
    (state.phase === 'IDLE' && !!state.resume) ||
    [
      'PREVIEWING',
      'LOADING',
      'STARTING',
      'MOVING',
      'PAUSED',
      'CLEARING',
    ].includes(phase);
  return (
    <ScrollView
      className="flex-1 bg-background"
      keyboardShouldPersistTaps="handled"
    >
      <View className="bg-primary px-6 py-5">
        <Text className="mx-auto w-full max-w-5xl text-xl font-semibold text-white">
          Kiểm tra hàng hóa tại cổng ra
        </Text>
      </View>
      <View
        className={
          phase === 'LOADING'
            ? 'mx-auto w-full max-w-5xl p-5'
            : 'mx-auto w-full max-w-2xl p-5'
        }
      >
        <Card className="gap-4 p-6">
          {'message' in state && !!state.message && (
            <Text accessibilityLiveRegion="polite" className="text-destructive">
              {state.message}
            </Text>
          )}
          {phase === 'RESTORING' && <ActivityIndicator />}
          {phase === 'BLOCKED' && (
            <Action title="Thử lại" onPress={() => void session.restore()} />
          )}
          {phase === 'RETRY_FINISH' && (
            <Action
              title="Thử xác minh lại"
              onPress={() => void session.retryFinish()}
            />
          )}
          {phase === 'IDLE' && <ReceiptInput session={session} />}
          {phase === 'PREVIEWING' && (
            <Text>Đang xác thực mã và tải danh mục…</Text>
          )}
          {state.phase === 'LOADING' && (
            <BatchEditor session={session} batch={state} />
          )}
          {phase === 'STARTING' && <Text>Đang chờ máy chủ cho phép chạy…</Text>}
          {(state.phase === 'MOVING' ||
            state.phase === 'PAUSED' ||
            state.phase === 'CLEARING') && (
            <Conveyor scan={state} session={session} />
          )}
          {phase === 'VERIFYING' && (
            <>
              <ActivityIndicator size="large" />
              <Text variant="h3" accessibilityLiveRegion="polite">
                Đang đối chiếu hàng hóa…
              </Text>
            </>
          )}
          {state.phase === 'MISMATCH' && (
            <Differences
              rows={state.rows}
              checkingExpiry={state.checkingExpiry}
              session={session}
            />
          )}
          {state.phase === 'OPEN' && (
            <>
              <Text
                variant="h3"
                className="text-primary"
                accessibilityLiveRegion="polite"
              >
                {state.restored ? 'Đã xác nhận qua cổng' : 'Cổng đã mở'}
              </Text>
              <Text>
                {state.restored
                  ? 'Lượt kiểm tra này đã hoàn tất.'
                  : 'Hàng hóa khớp với hóa đơn. Mời bạn qua cổng.'}
              </Text>
              <Text variant="muted">Mã xác nhận · {state.attempt}</Text>
              <Action title="Khách tiếp theo" onPress={session.reset} />
            </>
          )}
          {cancellable && (
            <Action subtle title="Hủy phiên" onPress={session.reset} />
          )}
        </Card>
      </View>
    </ScrollView>
  );
}
