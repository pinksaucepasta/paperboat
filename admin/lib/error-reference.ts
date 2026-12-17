/**
 * The id an operator quotes for an error they saw: the control plane's `support_reference` (ApiError.reference), else one
 * minted once for that error (a bug in the page, a render error) and logged to the browser console. Next's digest is not a
 * reference: it goes to the tracker as its own tag (sentry-mask.ts).
 */
const minted = new WeakMap<object, string>()

const supportReference = /^support_[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$/
/** Whether `value` is a support reference as the control plane writes them: the only text shown or reported as one. */
export const isSupportReference = (value: unknown): value is string => typeof value === "string" && supportReference.test(value)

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
