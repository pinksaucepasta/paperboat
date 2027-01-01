import type { Options } from "@sentry/core"
import { publicConfig } from "@/lib/runtime-config"
import { maskLog } from "@/lib/log-line"
import { maskEvent, maskTransaction } from "@/lib/sentry-mask"

/**
 * One configuration for the browser, Node and edge runtimes: errors and sampled traces only; no replay, breadcrumbs,
 * user, cookies, headers, bodies or outgoing-request spans. Everything goes through the masks, and per-minute budgets
 * make a flood impossible. Without PAPERBOAT_SENTRY_DSN the SDK is off. The release is the build's commit.
 */
const dropped =
  /^(Breadcrumbs|HttpContext|BrowserSession|Console|Http|NodeFetch|Replay|ReplayCanvas|Feedback|GraphQLClient)$/

/** The share of requests and page loads whose trace is sent, unless PAPERBOAT_SENTRY_TRACES_SAMPLE_RATE says otherwise. */
export const defaultTracesSampleRate = 0.01

export type Limits = { eventsPerMinute: number; transactionsPerMinute: number; logsPerMinute: number }
export const defaultLimits: Limits = { eventsPerMinute: 10, transactionsPerMinute: 60, logsPerMinute: 60 }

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
  const logs = budget(limits.logsPerMinute)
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
    beforeSendLog: (log) => {
      const masked = maskLog(log)
      return masked && logs() ? masked : null
    },
    traceLifecycle: "static", // the SDK's default 'stream' ignores beforeSendTransaction: no mask, no budget, and GlitchTip takes transactions
    tracesSampleRate: tracesSampleRate > 0 ? tracesSampleRate : undefined,
    tracePropagationTargets: [],
    // A cancelled request is not a failure.
    ignoreErrors: [/^AbortError/, "ResizeObserver loop completed with undelivered notifications."],
    integrations: (defaults) => defaults.filter((integration) => !dropped.test(integration.name)),
  }
}

export const sentryOptions = (fallbackRate = defaultTracesSampleRate) => {
  const { sentryDsn, sentryTracesSampleRate } = publicConfig()
  // The release is read as a literal so Next inlines the build's commit.
  return buildSentryOptions(sentryDsn, process.env.NEXT_PUBLIC_SENTRY_RELEASE, sentryTracesSampleRate ?? fallbackRate)
}
