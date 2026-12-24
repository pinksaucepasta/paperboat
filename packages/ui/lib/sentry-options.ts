import type { Options } from "@sentry/core"
import { reportsToUs } from "@/lib/reporting"
import { maskEvent, maskTransaction } from "@/lib/sentry-mask"

/**
 * One configuration for the browser, Node and edge runtimes. Errors and sampled traces: no session replay, no breadcrumbs
 * (they would carry console output, clicks and request URLs), no user, cookie, header, body or query collection, no outgoing-request
 * spans or trace headers; every event goes through maskEvent and every transaction through maskTransaction (route name, ids
 * and timings only). Two budgets make a flood impossible whatever the cause: at most `eventsPerMinute` error events and
 * `transactionsPerMinute` transactions leave a process (the rest are dropped here, before the network).
 * Without NEXT_PUBLIC_SENTRY_DSN the SDK is off and reports nothing. The release is the build's commit (next.config.ts).
 */
/** Integrations that collect request data, breadcrumbs, sessions, replay or feedback: never run here. */
const dropped = /^(Breadcrumbs|HttpContext|BrowserSession|Console|Http|NodeFetch|Replay|ReplayCanvas|Feedback|GraphQLClient)$/

/** The share of requests and page loads whose trace is sent: this app's one value, NEXT_PUBLIC_SENTRY_TRACES_SAMPLE_RATE (read at build for the browser, at run time on the server). */
export const defaultTracesSampleRate = 0.01
/** An unset value is `fallback`; anything that is not a number from 0 to 1 turns traces off. */
export function parseRate(raw: string | undefined, fallback: number): number {
  if (raw === undefined || raw.trim() === "") return fallback
  const rate = Number(raw)
  return Number.isFinite(rate) && rate >= 0 && rate <= 1 ? rate : 0
}

export type Limits = { eventsPerMinute: number; transactionsPerMinute: number }
export const defaultLimits: Limits = { eventsPerMinute: 10, transactionsPerMinute: 60 }

/** A fixed-window counter: true while fewer than `max` have been admitted in the current minute. */
export function budget(max: number, now: () => number = Date.now): () => boolean {
  let start = 0
  let used = 0
  return () => {
    const at = now()
    if (at - start >= 60_000) {
      start = at
      used = 0
    }
    return used++ < max
  }
}

export const buildSentryOptions = (
  dsn: string | undefined,
  release: string | undefined,
  tracesSampleRate = 0,
  limits: Limits = defaultLimits,
): Options => {
  const errors = budget(limits.eventsPerMinute)
  const transactions = budget(limits.transactionsPerMinute)
  return {
    dsn,
    enabled: Boolean(dsn),
    release: release || undefined,
    environment: process.env.NODE_ENV,
    dataCollection: { userInfo: false, cookies: false, httpHeaders: false, httpBodies: [], urlQueryParams: false },
    sendClientReports: false,
    maxBreadcrumbs: 0,
    beforeBreadcrumb: () => null,
    beforeSend: (event, hint) => (errors() ? maskEvent(event, hint) : null),
    beforeSendTransaction: (event) => (transactions() ? maskTransaction(event) : null),
    traceLifecycle: "static", // the SDK's default 'stream' ignores beforeSendTransaction: no mask, no budget, and GlitchTip takes transactions
    tracesSampleRate: tracesSampleRate > 0 ? tracesSampleRate : undefined,
    tracePropagationTargets: [],
    // A cancelled request is not a failure.
    ignoreErrors: [/^AbortError/, "ResizeObserver loop completed with undelivered notifications."],
    integrations: (defaults) => defaults.filter((integration) => !dropped.test(integration.name)),
  }
}

/** One build serves every server: nothing leaves an installation that is somebody's own (lib/reporting.ts). */
export function onlyFromOurs(options: Options, allowed = reportsToUs): Options {
  const { beforeSend, beforeSendTransaction } = options
  return {
    ...options,
    beforeSend: async (event, hint) => ((await allowed()) ? (beforeSend?.(event, hint) ?? null) : null),
    beforeSendTransaction: async (event, hint) => ((await allowed()) ? (beforeSendTransaction?.(event, hint) ?? null) : null),
  }
}

// Read as literals so Next inlines them into the browser bundle.
export const sentryOptions = onlyFromOurs(buildSentryOptions(
  process.env.NEXT_PUBLIC_SENTRY_DSN,
  process.env.NEXT_PUBLIC_SENTRY_RELEASE,
  parseRate(process.env.NEXT_PUBLIC_SENTRY_TRACES_SAMPLE_RATE, defaultTracesSampleRate),
))
