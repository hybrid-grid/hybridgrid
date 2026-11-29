import { useEffect, useRef, useState } from 'react'

/**
 * Returns value, but changes at most once per intervalMs: the first
 * change shows at once, later ones within the interval are held and the
 * newest is shown when it ends. A -j32 build sends dozens of frames a
 * second; without this every count on screen flickers with each one.
 */
export function useThrottledValue<T>(value: T, intervalMs: number): T {
  const [shown, setShown] = useState(value)
  const lastRef = useRef(0)

  useEffect(() => {
    if (Object.is(value, shown)) return
    const wait = lastRef.current + intervalMs - Date.now()
    if (wait <= 0) {
      lastRef.current = Date.now()
      setShown(value)
      return
    }
    const id = setTimeout(() => {
      lastRef.current = Date.now()
      setShown(value)
    }, wait)
    return () => clearTimeout(id)
  }, [value, shown, intervalMs])

  return shown
}
