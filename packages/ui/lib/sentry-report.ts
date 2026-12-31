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
  if (error.code === "invalid_response") return true // it answered, with what the page cannot read
  if (refused(error)) return false
  return !(error.status === 0 || error.status === 502 || error.status === 503 || error.status === 504)
}

const refused = (error: ApiError) => error.status >= 400 && error.status < 500

/** Refusals only support can lift, so the person needs the reference to ask. */
const forSupport = new Set([
  "account_banned",
  "ip_blocked",
  "address_blocked",
  "sso_organization_conflict",
  "billing_reconciliation_required",
  "provider_outcome_unknown",
  "topup_amount_mismatch",
])

/**
 * Whether `error` is shown with its reference: only what the person cannot solve, and only when the reference finds
 * something. A refusal (4xx: a mistyped name, a machine that is offline, no permission, a plan's limit) says itself what to
 * do, so it shows none, except the few that support has to lift. A failure shows the server's own reference, or one
 * minted for an error without it, which is found by its tag when reported (above). What the browser made with no answer
 * from Paperboat (offline, timeout: status 0) was never reported and never reached the server: none is shown.
 */
export function mintsFindableReference(error: unknown): boolean {
  if (!(error instanceof ApiError)) return true
  if (refused(error)) return Boolean(error.reference) && forSupport.has(error.code)
  return Boolean(error.reference) || reportsShownError(error)
}
