import { captureException } from "@sentry/core"
import { ApiError } from "@/lib/api-error"

const reported = new WeakSet<object>()

/**
 * Reports an error a person was shown, once per error: the unexpected ones (a bug in the page, a 5xx, no answer at all).
 * A 4xx is the control plane's answer, not a failure. An unreachable or overloaded control plane (no answer, 502, 503,
 * 504) is shown as "temporarily unavailable" and is the server's outage, which server-side route health and the
 * canaries report; reporting it from every open console only floods the browser project (GlitchTip CONSOLE-15).
 * A 500 is still reported: the control plane answered with a fault. maskEvent tags the event with the reference shown.
 */
export function reportShownError(error: unknown) {
  if (typeof error !== "object" || error === null || reported.has(error) || !reportsShownError(error)) return
  reported.add(error)
  captureException(error)
}

/** Whether a shown error is unexpected enough to report: not a 4xx answer and not an unavailable control plane. */
export function reportsShownError(error: unknown): boolean {
  if (!(error instanceof ApiError)) return true
  if (error.status >= 400 && error.status < 500) return false
  return !(error.status === 0 || error.status === 502 || error.status === 503 || error.status === 504)
}

/** Refusals of what the person typed (a wrong password or code, a password the rules refuse): nothing for support to look up. */
const typos = new Set([
  "wrong_credentials",
  "wrong_code",
  "invalid_credentials",
  "invalid_code",
  "mfa_invalid",
  "password_common",
  "password_rules",
])

/**
 * Whether the reference shown for `error` finds anything: the server's own, or one minted for an error without it. Minted
 * ones are found by their tag when reported (above). What the browser made with no answer from Paperboat (the offline
 * notice, code network or timeout, status 0) is never reported and never reached the server: a reference for it finds
 * nothing, so none is shown. The same holds for a refusal the console worded itself (a 4xx it made, a team bucket or
 * machine connection that failed in the browser), and for what the person can only have mistyped.
 */
export function mintsFindableReference(error: unknown): boolean {
  if (!(error instanceof ApiError)) return true
  return !typos.has(error.code) && (Boolean(error.reference) || reportsShownError(error))
}
