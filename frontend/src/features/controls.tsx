import { Button } from '@/components/ui/button';
import { Text } from '@/components/ui/text';

type Props = {
  title: string;
  onPress: () => void;
  disabled?: boolean;
  subtle?: boolean;
  highlight?: boolean;
  label?: string;
};
export function Action({
  title,
  onPress,
  disabled,
  subtle,
  highlight,
  label,
}: Props) {
  return (
    <Button
      accessibilityLabel={label ?? title}
      accessibilityState={{ disabled: !!disabled }}
      disabled={disabled}
      onPress={onPress}
      variant={subtle ? 'outline' : highlight ? 'secondary' : 'default'}
      className="min-h-12 h-auto rounded-xl"
    >
      <Text className="font-semibold">{title}</Text>
    </Button>
  );
}
export const money = (v: number) => v.toLocaleString('vi-VN') + ' ₫';
