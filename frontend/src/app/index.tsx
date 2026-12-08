import { useEffect, useState } from 'react';
import { ActivityIndicator, Image, ScrollView, View } from 'react-native';
import { SafeAreaView } from 'react-native-safe-area-context';
import { CircleAlert } from 'lucide-react-native';
import { Alert, AlertDescription } from '@/components/ui/alert';
import { Badge } from '@/components/ui/badge';
import { Card } from '@/components/ui/card';
import { Text } from '@/components/ui/text';
import {
  AlertDialog,
  AlertDialogTrigger,
  AlertDialogContent,
  AlertDialogTitle,
  AlertDialogDescription,
  AlertDialogFooter,
  AlertDialogAction,
  AlertDialogCancel,
} from '@/components/ui/alert-dialog';
import { Button } from '@/components/ui/button';
import { Separator } from '@/components/ui/separator';
import { Action, money } from '@/features/controls';
import { Scanner } from '@/features/scanner';
import { Payment } from '@/features/payment';
import {
  abandon,
  checkout,
  edit,
  restore,
  run,
  start,
  useShop,
  watchSession,
} from '@/lib/session';

export default function Home() {
  const { session, ready, busy, error, pollError, recovery } = useShop();
  const [scanning, setScanning] = useState(false);
  useEffect(() => {
    const unwatch = watchSession();
    void run(restore);
    return unwatch;
  }, []);
  const cart = session?.cart;
  const count = cart?.items.reduce((sum, item) => sum + item.quantity, 0) ?? 0;
  const locked = busy || !!session?.key;
  const visibleError = error || pollError;
  return (
    <SafeAreaView className="flex-1 bg-primary" edges={['top']}>
      <View className="w-full max-w-lg self-center flex-row items-center gap-3 px-5 py-4">
        <Image
          accessibilityLabel="Logo 13 Market"
          className="shrink-0 rounded-xl"
          style={{ width: 52, height: 52 }}
          resizeMode="contain"
          source={require('../../assets/images/logo.png')}
        />
        <Text className="text-lg font-bold text-primary-foreground">
          Smart Self-Checkout
        </Text>
      </View>
      <SafeAreaView
        className="flex-1 bg-background"
        edges={['bottom', 'left', 'right']}
      >
        <ScrollView
          keyboardShouldPersistTaps="handled"
          contentContainerStyle={{ alignItems: 'center', paddingBottom: 32 }}
        >
          <View className="w-full max-w-lg gap-5 px-5 pt-6">
            {!!visibleError && (
              <Alert icon={CircleAlert} variant="destructive">
                <AlertDescription>{visibleError}</AlertDescription>
              </Alert>
            )}
            {recovery ? (
              <>
                <Text>
                  {recovery === 'missing-cart'
                    ? 'Giỏ hàng này không còn tồn tại.'
                    : 'Không thể khôi phục phiên mua sắm đã lưu.'}
                </Text>
                <Action
                  title="Mở giỏ mới"
                  disabled={busy}
                  onPress={() => void run(start)}
                />
              </>
            ) : session?.order && session.payment ? (
              <Payment
                key={session.order.order_id}
                order={session.order}
                payment={session.payment}
                busy={busy}
              />
            ) : scanning && cart ? (
              <>
                <Text variant="h3">Quét sản phẩm</Text>
                <Scanner close={() => setScanning(false)} />
              </>
            ) : (
              <>
                <Card className="gap-3 rounded-2xl p-5">
                  <View className="flex-row flex-wrap items-center justify-between gap-2">
                    <Text variant="h3">Giỏ hàng của bạn</Text>
                    <Badge variant="secondary">
                      <Text>{count} sản phẩm</Text>
                    </Badge>
                  </View>
                  <View className="gap-1">
                    <Text variant="muted">Tổng tiền</Text>
                    <Text className="text-4xl font-bold text-primary">
                      {cart ? money(cart.total_amount) : '—'}
                    </Text>
                  </View>
                </Card>
                {!cart ? (
                  <>
                    {busy ? (
                      <ActivityIndicator accessibilityLabel="Đang mở giỏ hàng" />
                    ) : (
                      <Action
                        title={!ready && error ? 'Thử lại' : 'Mở giỏ hàng'}
                        onPress={() => void run(ready ? start : restore)}
                      />
                    )}
                  </>
                ) : (
                  <>
                    <Action
                      title="Quét sản phẩm"
                      disabled={locked}
                      onPress={() => setScanning(true)}
                    />
                    <Text variant="h3">Sản phẩm trong giỏ</Text>
                    {!cart.items.length && (
                      <Card className="gap-2 p-5">
                        <Text className="font-semibold">
                          Giỏ hàng đang trống
                        </Text>
                        <Text variant="muted">
                          Quét mã vạch trên bao bì để thêm sản phẩm đầu tiên.
                        </Text>
                      </Card>
                    )}
                    {cart.items.map((item) => (
                      <Card key={item.barcode} className="gap-3 p-4">
                        <View className="flex-row gap-3 justify-between">
                          <Text className="flex-1 font-semibold">
                            {item.name}
                          </Text>
                          <View className="items-end">
                            {item.subtotal !== undefined && (
                              <Text className="font-semibold">
                                {money(item.subtotal)}
                              </Text>
                            )}
                            <Text variant="muted">
                              {money(item.price)} / món
                            </Text>
                          </View>
                        </View>
                        <View className="flex-row items-center gap-3">
                          <Action
                            subtle
                            title="−"
                            label={'Giảm số lượng ' + item.name}
                            disabled={locked || item.quantity <= 1}
                            onPress={() =>
                              void run(() =>
                                edit(item.barcode, item.quantity - 1),
                              )
                            }
                          />
                          <Text>{item.quantity}</Text>
                          <Action
                            subtle
                            title="+"
                            label={'Tăng số lượng ' + item.name}
                            disabled={locked}
                            onPress={() =>
                              void run(() =>
                                edit(item.barcode, item.quantity + 1),
                              )
                            }
                          />
                          <Button
                            variant="ghost"
                            accessibilityLabel={'Xóa ' + item.name}
                            disabled={locked}
                            onPress={() =>
                              void run(() => edit(item.barcode, 0))
                            }
                          >
                            <Text>Xóa</Text>
                          </Button>
                        </View>
                      </Card>
                    ))}
                    {!!cart.items.length && <Separator />}
                    {!!cart.items.length && (
                      <Action
                        highlight
                        title={
                          session?.key
                            ? 'Tiếp tục thanh toán'
                            : 'Thanh toán · ' + money(cart.total_amount)
                        }
                        disabled={busy}
                        onPress={() => void run(checkout)}
                      />
                    )}
                    <AlertDialog>
                      <AlertDialogTrigger asChild>
                        <Button variant="ghost" disabled={locked}>
                          <Text>Bỏ giỏ hàng</Text>
                        </Button>
                      </AlertDialogTrigger>
                      <AlertDialogContent>
                        <AlertDialogTitle>Bỏ giỏ hàng này?</AlertDialogTitle>
                        <AlertDialogDescription>
                          Các sản phẩm trong giỏ sẽ được bỏ khỏi phiên mua sắm.
                        </AlertDialogDescription>
                        <AlertDialogFooter>
                          <AlertDialogCancel>
                            <Text>Giữ giỏ hàng</Text>
                          </AlertDialogCancel>
                          <AlertDialogAction onPress={() => void run(abandon)}>
                            <Text>Bỏ giỏ hàng</Text>
                          </AlertDialogAction>
                        </AlertDialogFooter>
                      </AlertDialogContent>
                    </AlertDialog>
                  </>
                )}
              </>
            )}
          </View>
        </ScrollView>
      </SafeAreaView>
    </SafeAreaView>
  );
}
