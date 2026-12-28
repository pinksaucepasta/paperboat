import type { ServerTrace } from "@/lib/error-reference"

/** Error envelope returned by the control plane: `{ error: { code, message } }`. */
export class ApiError extends Error {
  constructor(
    readonly status: number,
    readonly code: string,
    message: string,
    /** The error's `details`, for errors whose next step needs them (e.g. sso_review_required). */
    readonly details?: unknown,
    /** The server's Retry-After, in milliseconds, when it sent one (e.g. 429). */
    readonly retryAfterMs?: number,
    /** The server's support reference and request id for this answer; absent when no server answered. */
    trace?: ServerTrace,
  ) {
    super(message)
    this.reference = trace?.reference
    this.requestId = trace?.requestId
  }
  readonly reference?: string
  readonly requestId?: string
}

/** Whether a read is tried again: two more tries, except for what will not change on retry (a refusal, a service the server has not set up). */
export const worthRetrying = (failures: number, error: unknown) =>
  failures < 2 &&
  !(
    error instanceof ApiError &&
    ((error.status >= 400 && error.status < 500) || error.code.endsWith("_not_configured"))
  )

/** A refusal retrying cannot fix, whose sentence the page shows instead of "Couldn't load": a 403. */
export const isFinalRefusal = (error: unknown): error is ApiError => error instanceof ApiError && error.status === 403

/** What a failed load says: the server's own words when it refused (they name the cause), and whether trying again can help. */
export function loadFailure(error: Error | null): { sentence?: string; final: boolean } {
  if (!(error instanceof ApiError) || error.status < 400 || error.status >= 500) return { final: false }
  return { sentence: error.message, final: [400, 403, 404, 410, 422].includes(error.status) }
}
