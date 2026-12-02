import { Radio } from 'lucide-react'
import { cn } from '@/lib/utils'

export function BrandMark({ className = 'h-6 w-6' }: { className?: string }) {
  return (
    <span
      className={cn(
        'flex shrink-0 items-center justify-center rounded-(--radius-md) bg-(--color-signal) text-(--color-on-signal)',
        className,
      )}
      aria-hidden
    >
      <Radio className="h-3.5 w-3.5" strokeWidth={2.25} />
    </span>
  )
}
