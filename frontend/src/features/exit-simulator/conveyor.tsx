import { useEffect, useState } from 'react';
import { Animated, Easing, View } from 'react-native';
import { Text } from '@/components/ui/text';
import type { ExitSession, ExitState } from '@/lib/exit-session';
import { Action } from '../controls';

type Scanning = Extract<ExitState, { phase: 'MOVING' | 'PAUSED' | 'CLEARING' }>;
const travelToReaderMs = 720;
const leaveReaderMs = 480;
const rollerCount = 22;
const motionBudgetRatio = 0.7;

// Recompute after every step, including time spent paused at the reader.
export function motionDurationMs(
  motionDeadlineMs: number,
  remaining: number,
  leaving: boolean,
) {
  const availableMs = Math.max(0, motionDeadlineMs - performance.now());
  const stepsLeft = 2 * remaining - (leaving ? 1 : 0);
  const stepBudgetMs = (availableMs * motionBudgetRatio) / stepsLeft;
  return Math.min(stepBudgetMs, leaving ? leaveReaderMs : travelToReaderMs);
}

export function Conveyor({
  scan,
  session,
}: {
  scan: Scanning;
  session: ExitSession;
}) {
  const [position] = useState(() => new Animated.Value(0));
  const leaving = scan.phase === 'CLEARING';
  const paused = scan.phase === 'PAUSED';
  const index = leaving ? scan.read.length - 1 : scan.read.length;
  const unit = scan.units[index];
  const remaining = scan.units.length - index;
  const { motionDeadlineMs } = scan;
  useEffect(() => {
    if (paused) return;
    position.setValue(leaving ? 0.5 : 0);
    const motion = Animated.timing(position, {
      toValue: leaving ? 1 : 0.5,
      duration: motionDurationMs(motionDeadlineMs, remaining, leaving),
      easing: Easing.linear,
      useNativeDriver: false,
    });
    motion.start(({ finished }) => {
      if (!finished) return;
      if (leaving) void session.cleared(unit.id);
      else session.readUnit(unit.id);
    });
    return () => motion.stop();
  }, [
    motionDeadlineMs,
    leaving,
    paused,
    position,
    remaining,
    session,
    unit.id,
  ]);
  return (
    <>
      <View className="flex-row items-center justify-between">
        <Text variant="h3">{paused ? 'Tạm dừng' : 'Đang quét hàng'}</Text>
        <Text className="font-semibold">
          Đã đọc {scan.read.length} / {scan.units.length}
        </Text>
      </View>
      <View className="overflow-hidden rounded-xl bg-muted py-6">
        <View className="self-center rounded-t-lg bg-foreground px-4 py-2">
          <Text className="font-semibold text-white">Đầu đọc</Text>
        </View>
        <View className="h-32 flex-row items-center gap-1 border-y-8 border-foreground bg-muted-foreground px-1">
          {Array.from({ length: rollerCount }, (_, index) => (
            <View
              key={index}
              className="h-full flex-1 rounded-full bg-border opacity-40"
            />
          ))}
          <Animated.View
            style={{
              position: 'absolute',
              left: position.interpolate({
                inputRange: [0, 1],
                outputRange: ['-15%', '115%'],
              }),
              width: 100,
              marginLeft: -50,
            }}
          >
            <View className="items-center rounded-lg border-2 border-foreground bg-secondary py-3">
              <View className="mb-2 h-4 w-5 bg-white/60" />
              <View className="h-6 flex-row gap-0.5 bg-white p-1">
                {[2, 4, 1, 4, 2, 1, 3, 1, 2, 4, 2].map((width, index) => (
                  <View
                    key={index}
                    className="bg-foreground"
                    style={{ width }}
                  />
                ))}
              </View>
            </View>
          </Animated.View>
          <View
            className={
              paused
                ? 'absolute inset-y-0 left-1/2 w-1 bg-destructive'
                : 'absolute inset-y-0 left-1/2 w-1 bg-secondary'
            }
          />
        </View>
        <Text className="mt-4 text-center font-semibold">
          {unit.name} · {unit.barcode}
        </Text>
      </View>
      {paused && (
        <>
          <Text className="text-destructive">
            Không đọc được mã. Đặt lại món này sao cho mã vạch hướng lên trên.
          </Text>
          <Action
            title="Đặt lại và quét tiếp"
            onPress={() => session.readUnit(unit.id, 'reposition')}
          />
        </>
      )}
      <Text variant="muted">
        Hạn hoàn tất lượt quét ·{' '}
        {new Date(scan.deadline).toLocaleTimeString('vi-VN')}
      </Text>
    </>
  );
}
