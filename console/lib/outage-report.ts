import { captureException, withScope } from "@sentry/core"

/**
 * The error a server-side route reports when the control plane cannot be reached or answers with a fault: a fixed sentence
 * and code (the mask keeps both, see sentry-mask.ts `authored`) and a stack that starts at the route that failed, so
 * the source map shows its file:line. The network error itself is never attached: its text names hosts and addresses.
 */
export class UpstreamUnavailable extends Error {
  readonly code = "upstream_unavailable"
  constructor(site: string) {
    super(`An upstream did not answer (${site}).`)
    this.name = "UpstreamUnavailable"
  }
}

type Sink = (error: Error, tags: Record<string, string>) => void
const toTracker: Sink = (error, tags) =>
  withScope((scope) => {
    for (const [key, value] of Object.entries(tags)) scope.setTag(key, value)
    captureException(error)
  })
let sink: Sink = toTracker
let now = () => Date.now()
/** Tests collect the events instead of sending them, and drive the clock; no code does this in production. */
export function useOutageSink(next?: Sink, clock?: () => number): void {
  sink = next ?? toTracker
  now = clock ?? (() => Date.now())
  failing.clear() // streaks and cooldowns belong to the clock they were stamped with: a test file's leftovers must not leak into the next
  lastSent.clear()
}

const failing = new Set<string>()
const lastSent = new Map<string, number>()
/** A site that keeps flapping (one endpoint fails while others work) still sends at most one event per minute. */
const cooldownMs = 60_000
/** The errno-style name of a network failure (ECONNREFUSED, UND_ERR_CONNECT_TIMEOUT): upper-case words only, never text. */
const causeCode = /^[A-Z][A-Z0-9_]{2,40}$/

/**
 * Reports a failure of `site` once per streak: the first failure is captured, the ones after it are not until the site
 * succeeds again (`outageOver`). Under a control-plane outage the console would otherwise send one event per request.
 * `site` is a fixed name of the code path, so the sets stay as small as the number of call sites.
 */
export function reportOutage(site: string, error: unknown, reference?: string): void {
  if (failing.has(site)) return
  const at = now()
  if (at - (lastSent.get(site) ?? -cooldownMs) < cooldownMs) return // not marked failing: the next failure after the cooldown still reports
  failing.add(site)
  lastSent.set(site, at)
  const code = (error as { cause?: { code?: unknown } } | null)?.cause?.code
  const tags: Record<string, string> = { site }
  if (reference) tags.support_reference = reference
  if (typeof code === "string" && causeCode.test(code)) tags.cause_code = code
  sink(new UpstreamUnavailable(site), tags)
}

/** `site` worked: its next failure starts a new streak. */
export function outageOver(site: string): void {
  failing.delete(site)
}
