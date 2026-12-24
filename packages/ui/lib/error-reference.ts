/**
 * The id a person quotes to support for any error they saw. The server's `support_reference` (and `request_id`)
 * arrive in the error body and the Support-Reference / Request-Id headers; an error with none that is reported (a bug in
 * the page, a render error) gets a support reference of its own, minted once for that error and logged to the browser
 * console. An error with no answer from Paperboat (offline, timeout) shows none (sentry-report.ts mintsFindableReference). Next's digest is not a reference: it goes to the tracker as its own tag (sentry-mask.ts).
 */
export type ServerTrace = { reference?: string; requestId?: string }

const serverReference = /^support_[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$/
/** Whether `value` is a support reference as the control plane writes them: the only text a page may show as one. */
export const isSupportReference = (value: unknown): value is string =>
  typeof value === "string" && serverReference.test(value)
const requestId = /^[A-Za-z0-9_.:-]{1,128}$/

/** The server's ids from an error answer: its body's fields first, else its headers. Anything malformed is dropped. */
export function traceFrom(
  response: Response,
  body?: { support_reference?: unknown; request_id?: unknown } | null,
): ServerTrace {
  const reference = body?.support_reference ?? response.headers.get("support-reference")
  const request = body?.request_id ?? response.headers.get("request-id")
  return {
    reference: isSupportReference(reference) ? reference : undefined,
    requestId: typeof request === "string" && requestId.test(request) ? request : undefined,
  }
}

const minted = new WeakMap<object, string>()

/** `support_` + a random UUID v4, the form the control plane accepts (server supportreport.ValidReference). `crypto.randomUUID` exists only on HTTPS pages, so getRandomValues. */
export function newReference(): string {
  const bytes = crypto.getRandomValues(new Uint8Array(16))
  bytes[6] = (bytes[6] & 0x0f) | 0x40
  bytes[8] = (bytes[8] & 0x3f) | 0x80
  const hex = Array.from(bytes, (byte) => byte.toString(16).padStart(2, "0")).join("")
  return `support_${hex.slice(0, 8)}-${hex.slice(8, 12)}-${hex.slice(12, 16)}-${hex.slice(16, 20)}-${hex.slice(20)}`
}

/** The reference to show for `error`: the server's, or one minted (and logged) now. */
export function errorReference(error: unknown): string {
  if (typeof error === "object" && error !== null) {
    const { reference } = error as { reference?: unknown }
    if (typeof reference === "string" && reference) return reference
    const known = minted.get(error)
    if (known) return known
    const fresh = newReference()
    minted.set(error, fresh)
    console.error(`[paperboat] ${fresh}`, error)
    return fresh
  }
  // A thrown string or undefined cannot be remembered per value; each call is a new id.
  const fresh = newReference()
  console.error(`[paperboat] ${fresh}`, error)
  return fresh
}

/** The sentence for any thrown value. */
export function errorText(error: unknown): string {
  return error instanceof Error && error.message ? error.message : "Something went wrong."
}
