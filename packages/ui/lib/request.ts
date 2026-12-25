import { ApiError } from "@/lib/api-error"
import { withDeadline } from "@/lib/deadline"
import { traceFrom } from "@/lib/error-reference"

/*
 * How both apps ask the control plane: the deadline of a read, no answer and a refusal as an ApiError. The words are the
 * app's own, because the console speaks to customers and the panel to the people who run the server.
 */

export type ErrorBody = {
  code?: string
  message?: string
  details?: unknown
  support_reference?: string
  request_id?: string
}
export type Answer<T> = { data?: T; error?: ErrorBody }

/** How long a read may take before it fails as unanswered. */
const readTimeoutMs = 30_000

export const isRead = (init?: RequestInit) => !init?.method || init.method === "GET"

/**
 * A read the server never answers would hang its page, so reads always have a deadline (a caller's signal adds
 * cancellation, it doesn't remove it); writes, streams and uploads don't.
 */
export const bounded = (init: RequestInit = {}): RequestInit =>
  isRead(init) ? { ...init, signal: withDeadline(init.signal, readTimeoutMs) } : init

/**
 * Runs `ask`. A request that never got an answer (offline, a dropped connection) fails in the browser with "Failed to
 * fetch"; people are told what happened instead. Cancelled requests stay cancelled.
 */
export async function answered<T>(words: { timeout: string; network: string }, ask: () => Promise<T>): Promise<T> {
  try {
    return await ask()
  } catch (error) {
    if (error instanceof ApiError) throw error
    if (error instanceof DOMException && error.name === "AbortError") throw error
    const code = error instanceof DOMException && error.name === "TimeoutError" ? "timeout" : "network"
    throw new ApiError(0, code, words[code])
  }
}

/** The answer's JSON; null when it is none. */
export const readAnswer = <T>(response: Response): Promise<Answer<T> | null> => response.json().catch(() => null)

/** The error of an answer: the server's code and sentence, or `otherwise` when it sent none. */
export const refusal = (
  response: Response,
  error: ErrorBody | undefined,
  otherwise: { code: string; message: string },
  /** Codes the app words itself. */
  sentences: Record<string, string> = {},
) => {
  const code = error?.code ?? otherwise.code
  return new ApiError(
    response.status,
    code,
    sentences[code] ?? error?.message ?? otherwise.message,
    error?.details,
    retryAfterMs(response),
    traceFrom(response, error),
  )
}

/** Retry-After in milliseconds (seconds or an HTTP date), bounded to 10 minutes. */
export function retryAfterMs(response: Response, now = Date.now()): number | undefined {
  const value = response.headers.get("retry-after")?.trim()
  if (!value) return undefined
  const ms = /^\d+$/.test(value) ? Number(value) * 1000 : Date.parse(value) - now
  return Number.isFinite(ms) ? Math.min(Math.max(ms, 0), 600_000) : undefined
}

/**
 * A random request key. `crypto.randomUUID` exists only on HTTPS pages; `getRandomValues` works everywhere, including a
 * page opened by IP address.
 */
export function idempotencyKey(): string {
  const bytes = crypto.getRandomValues(new Uint8Array(16))
  return Array.from(bytes, (byte) => byte.toString(16).padStart(2, "0")).join("")
}
