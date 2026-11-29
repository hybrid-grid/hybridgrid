import { useEffect, useRef, useState } from 'react'

const easeOutCubic = (t: number) => 1 - (1 - t) ** 3

function prefersReducedMotion(): boolean {
  return typeof window !== 'undefined' && window.matchMedia?.('(prefers-reduced-motion: reduce)').matches
}

/**
 * Tweens from the number on screen to target over durationMs. A new
 * target mid-tween continues from wherever the number is, so it never
 * snaps back.
 */
export function useAnimatedNumber(target: number, durationMs = 800): number {
  const [shown, setShown] = useState(target)
  const shownRef = useRef(target)

  useEffect(() => {
    const from = shownRef.current
    if (from === target || !Number.isFinite(target) || !Number.isFinite(from) || prefersReducedMotion()) {
      shownRef.current = target
      setShown(target)
      return
    }
    const start = performance.now()
    let frame = 0
    const step = (t: number) => {
      const p = Math.min(1, (t - start) / durationMs)
      const v = from + (target - from) * easeOutCubic(p)
      shownRef.current = v
      setShown(v)
      if (p < 1) frame = requestAnimationFrame(step)
    }
    frame = requestAnimationFrame(step)
    return () => cancelAnimationFrame(frame)
  }, [target, durationMs])

  return shown
}
