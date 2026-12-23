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

/** A refusal retrying cannot fix, whose sentence the page shows instead of "Couldn't load": a 403. */
export const isFinalRefusal = (error: unknown): error is ApiError => error instanceof ApiError && error.status === 403
