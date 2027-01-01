/**
 * A signal that aborts when the caller cancels or when `ms` pass, whichever comes first. A caller's
 * signal never removes the deadline: both apply.
 */
export function withDeadline(signal: AbortSignal | null | undefined, ms: number): AbortSignal {
  const deadline = AbortSignal.timeout(ms)
  if (!signal) return deadline
  // By hand, as AbortSignal.any is missing in browsers from before 2024 (Safari 17.3, Chrome 115), which then make no request.
  const either = new AbortController()
  for (const source of [signal, deadline]) {
    if (source.aborted) either.abort(source.reason)
    else source.addEventListener("abort", () => either.abort(source.reason), { once: true, signal: either.signal })
  }
  return either.signal
}
