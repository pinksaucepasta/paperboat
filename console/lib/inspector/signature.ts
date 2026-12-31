import { bytesOf } from "@/lib/inspector/body"
import { headerOf } from "@/lib/inspector/capture"
import type { Capture } from "@/lib/inspector/feed"

/**
 * Webhook signatures, checked and made in this browser with a secret the person typed: it is an argument here and state of
 * the open page, never stored, sent or logged.
 */
export type Scheme = "stripe" | "github" | "standard"

export const schemeNames: Record<Scheme, string> = {
  stripe: "Stripe",
  github: "GitHub",
  standard: "Standard Webhooks",
}

type Headers = Record<string, string[]>
type Bytes = Uint8Array<ArrayBuffer>

/** Seconds a receiver usually accepts between a signature's time and its own clock (Stripe's and Svix's libraries). */
const TOLERANCE = 300

/** Which provider signed these headers, if one did. */
export function schemeOf(headers: Headers | null): Scheme | undefined {
  if (headerOf(headers, "Stripe-Signature")) return "stripe"
  if (headerOf(headers, "X-Hub-Signature-256")) return "github"
  // v1a is made with a private key: a shared secret can't check it.
  if (/(^| )v1,/.test(standard(headers).signature)) return "standard"
}

/** Standard Webhooks' three headers, under their own names or Svix's. */
function standard(headers: Headers | null) {
  const prefix = headerOf(headers, "webhook-signature") ? "webhook" : "svix"
  return {
    prefix,
    id: headerOf(headers, `${prefix}-id`),
    time: headerOf(headers, `${prefix}-timestamp`),
    signature: headerOf(headers, `${prefix}-signature`),
  }
}

const stripeParts = (header: string) =>
  header.split(",").map((part): [string, string] => {
    const equals = part.indexOf("=")
    return [part.slice(0, equals).trim(), part.slice(equals + 1).trim()]
  })

/** What the signature covers besides the body and says when it was made; empty for GitHub. */
export function signedTime(scheme: Scheme, headers: Headers | null): number | undefined {
  const time =
    scheme === "stripe"
      ? stripeParts(headerOf(headers, "Stripe-Signature")).find(([name]) => name === "t")?.[1]
      : scheme === "standard"
        ? standard(headers).time
        : ""
  return time && /^\d{1,12}$/.test(time) ? Number(time) : undefined
}

/** Too old for a receiver that reads it at `at`, or from its future. */
export const isStale = (scheme: Scheme, headers: Headers | null, at: number) => {
  const time = signedTime(scheme, headers)
  return time !== undefined && Math.abs(at / 1000 - time) > TOLERANCE
}

/** Why the signature of a capture can't be checked or made again: the exact body it covers isn't here. */
export function unsignable(record: Capture): string | undefined {
  if (record.request_body_state === "truncated") return "Only the start of the body was kept, so it can’t be checked."
  if (record.request_bytes > 0 && !record.request_body) return "The body wasn’t kept, so it can’t be checked."
  const encoding = headerOf(record.request_headers, "Content-Encoding").trim().toLowerCase()
  if (encoding && encoding !== "identity")
    return "The body arrived compressed and was kept unpacked, so it can’t be checked."
}

export const requestBytes = (record: Capture): Bytes =>
  record.request_body_encoding === "base64"
    ? bytesOf(record.request_body ?? "")
    : new TextEncoder().encode(record.request_body ?? "")

const hex = (bytes: Uint8Array) => Array.from(bytes, (byte) => byte.toString(16).padStart(2, "0")).join("")
const base64 = (bytes: Uint8Array) => btoa(String.fromCharCode(...bytes))

async function hmac(hash: "SHA-256" | "SHA-1", secret: Bytes, prefix: string, body: Bytes) {
  const key = await crypto.subtle.importKey("raw", secret, { name: "HMAC", hash }, false, ["sign"])
  const lead = new TextEncoder().encode(prefix)
  const data = new Uint8Array(lead.length + body.length)
  data.set(lead)
  data.set(body, lead.length)
  return new Uint8Array(await crypto.subtle.sign("HMAC", key, data))
}

const text = (secret: string): Bytes => new TextEncoder().encode(secret)

/** Standard Webhooks' secret is base64 after "whsec_"; Stripe's starts the same but is used as it is written. */
function standardKey(secret: string): Bytes {
  try {
    const key = bytesOf(secret.replace(/^whsec_/, ""))
    if (key.length) return key
  } catch {
    // Said below.
  }
  throw new Error("This isn’t a Standard Webhooks secret. It’s base64, usually after “whsec_”.")
}

/** Whether the signature is the one this secret makes for this body. */
export async function isSigned(scheme: Scheme, headers: Headers | null, body: Bytes, secret: string) {
  if (scheme === "github") {
    const signature = `sha256=${hex(await hmac("SHA-256", text(secret), "", body))}`
    return headerOf(headers, "X-Hub-Signature-256").trim().toLowerCase() === signature
  }
  if (scheme === "stripe") {
    const parts = stripeParts(headerOf(headers, "Stripe-Signature"))
    const time = parts.find(([name]) => name === "t")?.[1] ?? ""
    const signature = hex(await hmac("SHA-256", text(secret), `${time}.`, body))
    return parts.some(([name, value]) => name === "v1" && value.toLowerCase() === signature)
  }
  const { id, time, signature } = standard(headers)
  const made = `v1,${base64(await hmac("SHA-256", standardKey(secret), `${id}.${time}.`, body))}`
  return signature.split(" ").includes(made)
}

/** The headers that sign `body` now, under the names the capture has them; the message id stays, so it is still the same event. */
export async function sign(scheme: Scheme, headers: Headers | null, body: Bytes, secret: string, now: number) {
  const nameOf = (wanted: string) =>
    Object.keys(headers ?? {}).find((name) => name.toLowerCase() === wanted.toLowerCase()) ?? wanted
  const time = String(Math.floor(now / 1000))
  if (scheme === "stripe") {
    const signature = hex(await hmac("SHA-256", text(secret), `${time}.`, body))
    return { [nameOf("Stripe-Signature")]: [`t=${time},v1=${signature}`] }
  }
  if (scheme === "github") {
    const signed: Headers = {
      [nameOf("X-Hub-Signature-256")]: [`sha256=${hex(await hmac("SHA-256", text(secret), "", body))}`],
    }
    // GitHub sends its older signature along; left alone it would be the wrong one.
    if (headerOf(headers, "X-Hub-Signature"))
      signed[nameOf("X-Hub-Signature")] = [`sha1=${hex(await hmac("SHA-1", text(secret), "", body))}`]
    return signed
  }
  const { prefix, id } = standard(headers)
  const signature = base64(await hmac("SHA-256", standardKey(secret), `${id}.${time}.`, body))
  return { [nameOf(`${prefix}-timestamp`)]: [time], [nameOf(`${prefix}-signature`)]: [`v1,${signature}`] }
}
