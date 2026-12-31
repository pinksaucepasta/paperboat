import { compactJson, layoutJson } from "@/lib/inspector/body"
import { headerEdits, headerLines, pathOf, type ReplayEdit } from "@/lib/inspector/capture"
import type { Capture } from "@/lib/inspector/feed"
import { isStale, requestBytes, schemeOf, sign, signedTime, unsignable, type Scheme } from "@/lib/inspector/signature"

/** An edited replay as it is typed. It holds its request, which may leave the list meanwhile. */
export type Draft = { record: Capture; method: string; path: string; headers: string; body: string; sign: boolean }

/** A machine takes 64 KB for a whole request over the encrypted channel; the same limit as `pb tunnel replay --data`. */
const MAX_EDIT = 48 << 10
const MAX_SHOWN = 256 << 10

const isJson = (text: string) => {
  try {
    JSON.parse(text)
    return true
  } catch {
    return false
  }
}

/** Whether the body can be edited as text; one that was cut or is binary is sent as it was. */
export const editableBody = (record: Capture) =>
  record.request_body_encoding !== "base64" &&
  (record.request_bytes === 0 || (record.request_body_state === "complete" && Boolean(record.request_body)))

/** The captured request as the editor starts with it, JSON laid out to be read. */
export function draftOf(record: Capture): Draft {
  const raw = record.request_body ?? ""
  const laidOut = isJson(raw) ? layoutJson(raw)?.text : undefined
  return {
    record,
    method: record.method,
    path: pathOf(record.url),
    headers: headerLines(record.request_headers),
    body: laidOut && laidOut.length <= MAX_SHOWN ? laidOut : raw,
    sign: false,
  }
}

/** The body as it goes out: untouched it stays the captured bytes, and JSON that came without spacing goes without. */
function bodyToSend(draft: Draft): string | undefined {
  const raw = draft.record.request_body ?? ""
  if (draft.body === draftOf(draft.record).body) return undefined
  return isJson(raw) && compactJson(raw) === raw && isJson(draft.body) ? compactJson(draft.body) : draft.body
}

/** Only what changed, as the machine takes it; nothing when the request is sent as it was. */
export async function editOf(draft: Draft, secret: string, now = Date.now()): Promise<ReplayEdit | undefined> {
  const { record } = draft
  const edit: ReplayEdit = {}
  // An empty path would mean the captured one to the machine.
  if (!draft.path.trim()) throw new Error("Write a path, starting with /.")
  if (draft.method !== record.method) edit.method = draft.method
  if (draft.path !== pathOf(record.url)) edit.path = draft.path.trim()
  const headers = headerEdits(record.request_headers, draft.headers)
  const body = bodyToSend(draft)
  if (body !== undefined) edit.body = body
  const scheme = schemeOf(record.request_headers)
  if (draft.sign && secret && scheme && !(body === undefined && unsignable(record))) {
    const bytes = body === undefined ? requestBytes(record) : new TextEncoder().encode(body)
    Object.assign(headers, await sign(scheme, { ...record.request_headers, ...headers }, bytes, secret, now))
  }
  if (Object.keys(headers).length) edit.headers = headers
  if (new TextEncoder().encode(JSON.stringify(edit)).length > MAX_EDIT)
    throw new Error("A changed request can carry up to 48 KB.")
  return Object.keys(edit).length ? edit : undefined
}

const signedHeaders: Record<Scheme, string[]> = {
  stripe: ["Stripe-Signature"],
  github: ["X-Hub-Signature-256"],
  standard: ["webhook-signature", "svix-signature", "webhook-id", "svix-id", "webhook-timestamp", "svix-timestamp"],
}

/** What the person has to know about the signature this edit would go out with. */
export function signatureOfEdit(draft: Draft, now: number): { scheme: Scheme; problem: "changed" | "old" } | undefined {
  const { record } = draft
  const scheme = schemeOf(record.request_headers)
  if (!scheme) return undefined
  let headers: Record<string, string[]>
  try {
    headers = headerEdits(record.request_headers, draft.headers)
  } catch {
    headers = {}
  }
  const touched = (name: string) => Object.keys(headers).some((each) => each.toLowerCase() === name.toLowerCase())
  // Someone who wrote or removed the signature by hand knows what is sent.
  if (signedHeaders[scheme].some((name) => /signature/i.test(name) && touched(name))) return undefined
  if (bodyToSend(draft) !== undefined || signedHeaders[scheme].some(touched)) return { scheme, problem: "changed" }
  if (unsignable(record) || signedTime(scheme, record.request_headers) === undefined) return undefined
  return isStale(scheme, record.request_headers, now) ? { scheme, problem: "old" } : undefined
}

/** How many headers differ from the captured ones; lines that aren't headers yet count as none. */
export function changedHeaders(draft: Draft) {
  try {
    return Object.keys(headerEdits(draft.record.request_headers, draft.headers)).length
  } catch {
    return 0
  }
}
