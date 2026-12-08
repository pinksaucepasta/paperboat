import { captureException } from "@sentry/core"
import { ApiError } from "@/lib/api"

const reported = new WeakSet<object>()

/**
 * Reports an error a person was shown, once per error: the unexpected ones (a bug in the page, a 5xx, no answer at all).
 * A 4xx is the control plane's answer, not a failure. An unreachable or overloaded control plane (no answer, 502, 503,
 * 504) is shown as "temporarily unavailable" and is the server's outage, which server-side route health and the
 * canaries report; reporting it from every open console only floods the browser project (GlitchTip CONSOLE-15).
 * A 500 is still reported: the control plane answered with a fault. maskEvent tags the event with the reference shown.
 */
export function reportShownError(error: unknown) {
  if (typeof error !== "object" || error === null || reported.has(error)) return
  if (error instanceof ApiError && error.status >= 400 && error.status < 500) return
  if (error instanceof ApiError && (error.status === 0 || error.status === 502 || error.status === 503 || error.status === 504)) return
  reported.add(error)
  captureException(error)
}
