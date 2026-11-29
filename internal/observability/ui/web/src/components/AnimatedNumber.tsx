import { useAnimatedNumber } from '@/hooks/useAnimatedNumber'

interface AnimatedNumberProps {
  value: number
  /** Formats the in-between values too; default rounds to an integer. */
  format?: (n: number) => string
  durationMs?: number
  className?: string
}

/** A number that counts to its new value instead of jumping. */
export function AnimatedNumber({ value, format = (n) => String(Math.round(n)), durationMs, className }: AnimatedNumberProps) {
  const shown = useAnimatedNumber(value, durationMs)
  return <span className={className}>{format(shown)}</span>
}
