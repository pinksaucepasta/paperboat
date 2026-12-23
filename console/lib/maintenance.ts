/** What the server says while it is in maintenance (503, code `maintenance`), and how long to wait before asking again. */
export type Maintenance = { text: string; expectedEnd?: string; retryMs: number }

const defaultRetryMs = 60_000

/** Reads a maintenance answer; undefined for every other answer, whose body stays unread. */
export async function maintenanceFrom(response: Response): Promise<Maintenance | undefined> {
  if (response.status !== 503) return
  const body = (await response
    .clone()
    .json()
    .catch(() => null)) as { error?: { code?: unknown; details?: { text?: unknown; expected_end?: unknown } | null } } | null
  if (body?.error?.code !== "maintenance") return
  const { text, expected_end: end } = body.error.details ?? {}
  const seconds = Number(response.headers.get("retry-after"))
  return {
    text: typeof text === "string" ? text : "",
    expectedEnd: typeof end === "string" ? end : undefined,
    retryMs: seconds > 0 ? Math.min(seconds * 1000, 600_000) : defaultRetryMs,
  }
}

/*
 * The state of this page (browser only). `send` in lib/api.ts puts it on; while it is on, one timer asks whether it is over
 * and every other request stays quiet: reads wait, changes are refused here.
 */
let current: Maintenance | undefined
let timer: ReturnType<typeof setTimeout> | undefined
let asking: Promise<void> | undefined
const listeners = new Set<() => void>()

export const maintenance = () => current
export function watchMaintenance(listener: () => void): () => void {
  listeners.add(listener)
  return () => void listeners.delete(listener)
}

function set(next: Maintenance | undefined) {
  if (next && current && next.text === current.text && next.expectedEnd === current.expectedEnd) return
  current = next
  for (const listener of [...listeners]) listener()
}

function askIn(ms: number) {
  clearTimeout(timer)
  timer = setTimeout(() => void askNow(), ms)
}

export function startMaintenance(found: Maintenance): void {
  if (!current) askIn(found.retryMs)
  set(found)
}

/** Asks whether it is over: after the server's Retry-After, when the tab gets the focus, and on "Try again". */
export function askNow(): Promise<void> {
  asking ??= ask().finally(() => (asking = undefined))
  return asking
}

async function ask() {
  clearTimeout(timer)
  // Any path would do; this one needs no account and is the same small answer for everybody.
  const response = await fetch("/api/v1/client-configuration", { cache: "no-store", signal: AbortSignal.timeout(30_000) }).catch(() => undefined)
  const still = response && (await maintenanceFrom(response))
  // A server that is silent or failing meanwhile (being restarted) has not said that it is over.
  if (!still && response && response.status < 500) return set(undefined)
  if (still) set(still)
  askIn(still?.retryMs ?? defaultRetryMs)
}

/** Resolves when it is over; rejects when the caller gives up. */
export function maintenanceOver(signal?: AbortSignal | null): Promise<void> {
  return new Promise((resolve, reject) => {
    if (signal?.aborted) return reject(signal.reason)
    if (!current) return resolve()
    const stop = watchMaintenance(() => {
      if (current) return
      stop()
      signal?.removeEventListener("abort", abort)
      resolve()
    })
    const abort = () => {
      stop()
      reject(signal!.reason)
    }
    signal?.addEventListener("abort", abort, { once: true })
  })
}
