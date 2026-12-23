import { useEffect, useState } from "react"

/** A typed value once the typing has paused, so what it asks the server runs per value, not per keystroke. */
export function useSettled(value: string) {
  const [settled, setSettled] = useState(value)
  useEffect(() => {
    const timer = setTimeout(() => setSettled(value), 400)
    return () => clearTimeout(timer)
  }, [value])
  return settled
}
