import { useEffect, useState } from 'react';
import { Pressable, ScrollView, View } from 'react-native';
import { Text } from '@/components/ui/text';
import { Input } from '@/components/ui/input';
import { Action } from '../controls';
import type { ExitSession, ExitState } from '@/lib/exit-session';
import { validBarcode } from '@/lib/exit-api';

type Batch = Extract<ExitState, { phase: 'LOADING' | 'STARTING' }>;
export function BatchEditor({
  batch,
  session,
}: {
  batch: Batch;
  session: ExitSession;
}) {
  const [manual, setManual] = useState('');
  const { phase, latestExpiryMs, checkingExpiry } = batch;
  useEffect(() => {
    if (phase !== 'LOADING' || !Number.isFinite(latestExpiryMs)) return;
    // Long QR lifetimes may exceed the browser's signed 32-bit timer limit.
    let timer: ReturnType<typeof setTimeout>;
    function schedule() {
      const remaining = latestExpiryMs - performance.now();
      if (remaining <= 0) return session.checkLoading();
      timer = setTimeout(schedule, Math.min(Math.ceil(remaining), 2 ** 31 - 1));
    }
    schedule();
    const resume = () => {
      if (!document.hidden) void session.checkLoading();
    };
    if (typeof document === 'undefined') return () => clearTimeout(timer);
    document.addEventListener('visibilitychange', resume);
    window.addEventListener('pageshow', resume);
    window.addEventListener('focus', resume);
    return () => {
      clearTimeout(timer);
      document.removeEventListener('visibilitychange', resume);
      window.removeEventListener('pageshow', resume);
      window.removeEventListener('focus', resume);
    };
  }, [phase, latestExpiryMs, session]);
  const code = manual.trim();
  const { maxItems } = batch.receipt;
  const full = batch.units.length >= maxItems;
  const locked = full || !!checkingExpiry;
  const excess = batch.units.length - maxItems;
  async function addManual() {
    if (locked || !validBarcode(code)) return;
    if (await session.add(code))
      setManual((value) => (value === manual ? '' : value));
  }
  return (
    <>
      {checkingExpiry && <Text>Đang kiểm tra hạn mã…</Text>}
      <Text variant="muted">
        Đơn {batch.receipt.order} · Mã có hiệu lực đến{' '}
        {new Date(batch.receipt.expires).toLocaleTimeString('vi-VN')}
      </Text>
      <View className="gap-6 md:flex-row">
        <View className="gap-3 md:flex-1">
          <Text variant="large">Chọn sản phẩm</Text>
          <View className="flex-row items-center gap-2">
            <Input
              className="h-12 flex-1"
              accessibilityLabel="Mã vạch thủ công"
              placeholder="Nhập mã vạch"
              autoComplete="off"
              editable={!locked}
              autoCapitalize="none"
              autoCorrect={false}
              value={manual}
              onChangeText={setManual}
              onSubmitEditing={addManual}
            />
            <Action
              title="Thêm"
              disabled={locked || !validBarcode(code)}
              onPress={addManual}
            />
          </View>
          {!!manual && !validBarcode(code) && (
            <Text className="text-destructive">Mã vạch không hợp lệ.</Text>
          )}
          <ScrollView className="max-h-80" keyboardShouldPersistTaps="handled">
            {batch.products.map((product) => (
              <Pressable
                key={product.barcode}
                role="button"
                accessibilityLabel={'Thêm ' + product.name}
                disabled={locked}
                accessibilityState={{ disabled: locked }}
                onPress={() => session.add(product.barcode)}
                className="flex-row items-center gap-3 border-b border-border px-2 py-3 hover:bg-muted"
              >
                <View className="flex-1">
                  <Text className="font-semibold">{product.name}</Text>
                  <Text variant="muted">{product.barcode}</Text>
                </View>
                {!full && <Text className="text-2xl text-primary">+</Text>}
              </Pressable>
            ))}
          </ScrollView>
        </View>
        <View className="gap-3 rounded-xl bg-background p-4 md:flex-1">
          <Text variant="large">
            Băng chuyền · {batch.units.length}/{maxItems} món
          </Text>
          {full && (
            <Text accessibilityLiveRegion="polite" className="text-destructive">
              {excess > 0
                ? `Giới hạn đã thay đổi. Hãy xóa ít nhất ${excess} món để tiếp tục.`
                : 'Đã đủ số món tối đa. Xóa bớt món nếu muốn thêm món khác.'}
            </Text>
          )}
          {!batch.units.length && (
            <Text variant="muted">
              Chọn từng món hoặc nhập mã trên bao bì để đặt hàng lên băng
              chuyền.
            </Text>
          )}
          <ScrollView className="max-h-80">
            {batch.units.map((unit, index) => (
              <View key={unit.id} className="gap-1 border-b border-border py-2">
                <Text className="font-semibold">
                  {index + 1}. {unit.name}
                </Text>
                <Text variant="muted">{unit.barcode}</Text>
                <View className="flex-row flex-wrap justify-between gap-2">
                  <Pressable
                    role="button"
                    accessibilityLabel={'Mô phỏng lỗi đọc món ' + (index + 1)}
                    accessibilityState={{ selected: unit.unreadable }}
                    disabled={checkingExpiry}
                    onPress={() => session.edit(unit.id, 'toggle-read-error')}
                    className="py-2"
                  >
                    <Text
                      className={
                        unit.unreadable
                          ? 'text-destructive font-semibold'
                          : 'text-primary underline'
                      }
                    >
                      {unit.unreadable ? 'Bỏ lỗi đọc' : 'Mô phỏng lỗi đọc'}
                    </Text>
                  </Pressable>
                  <Pressable
                    role="button"
                    accessibilityLabel={'Xóa món ' + (index + 1)}
                    disabled={checkingExpiry}
                    onPress={() => session.edit(unit.id, 'remove')}
                    className="p-2"
                  >
                    <Text className="text-destructive">Xóa</Text>
                  </Pressable>
                </View>
              </View>
            ))}
          </ScrollView>
          <Action
            title="Bắt đầu băng chuyền"
            disabled={!!checkingExpiry || !batch.units.length || excess > 0}
            onPress={() => void session.start()}
          />
        </View>
      </View>
    </>
  );
}
