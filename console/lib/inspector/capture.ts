import type { Capture } from "@/lib/inspector/feed"

/** What an edited replay changes; a part left out is sent as captured (inspectorapi.replayEditWire). */
export type ReplayEdit = { method?: string; path?: string; headers?: Record<string, string[]>; body?: string }

type Headers = Record<string, string[]>

export const headerOf = (headers: Headers | null, name: string) => {
  const found = Object.entries(headers ?? {}).find(([key]) => key.toLowerCase() === name.toLowerCase())
  return found?.[1][0] ?? ""
}

/** Path and query of a captured URL (the machine may send an absolute URL or a path). */
export function pathOf(url: string) {
  try {
    const parsed = new URL(url, "http://capture.invalid")
    return parsed.pathname + parsed.search
  } catch {
    return url
  }
}

/** The address the visitor used: the machine sees plain HTTP, the edge's headers say what it was. */
export function publicUrl(record: Capture) {
  try {
    const parsed = new URL(record.url)
    const proto = headerOf(record.request_headers, "X-Forwarded-Proto")
    const host = headerOf(record.request_headers, "X-Forwarded-Host") || parsed.host
    return `${proto === "https" || proto === "http" ? proto : parsed.protocol.slice(0, -1)}://${host}${parsed.pathname}${parsed.search}`
  } catch {
    return record.url
  }
}

/** Who asked: the first address the edge named. */
export const visitorOf = (record: Capture) =>
  headerOf(record.request_headers, "X-Forwarded-For").split(",")[0].trim() ||
  headerOf(record.request_headers, "X-Real-Ip")

/** Headers the edge or the transport writes: not part of what a person sends, and an edited replay may not set them. */
export function fixedHeader(name: string) {
  const lower = name.toLowerCase()
  return (
    /^(host|forwarded|x-real-ip|content-length|connection|keep-alive|proxy-authenticate|proxy-authorization|te|trailer|transfer-encoding|upgrade)$/.test(
      lower,
    ) || /^(x-forwarded-|x-paperboat-|paperboat-)/.test(lower)
  )
}

const quote = (value: string) => `'${value.replaceAll("'", `'\\''`)}'`

/** The request as a curl command through the public address, or why there is none. */
export function curlOf(record: Capture): { command: string } | { refused: string } {
  if (record.request_body_encoding === "base64")
    return { refused: "A binary body can’t be written as a curl command. Use Replay." }
  if (record.request_body_state === "truncated" || (!record.request_body && record.request_bytes > 0))
    return { refused: "The request body wasn’t kept in full, so curl would send something else." }
  const parts = ["curl"]
  if (record.method !== "GET" || record.request_body) parts.push(`-X ${quote(record.method)}`)
  parts.push(quote(publicUrl(record)))
  for (const [name, values] of Object.entries(record.request_headers ?? {}).sort(([a], [b]) => a.localeCompare(b)))
    if (!fixedHeader(name) && name.toLowerCase() !== "accept-encoding")
      for (const value of values) parts.push(`-H ${quote(`${name}: ${value}`)}`)
  if (record.request_body) parts.push(`--data-raw ${quote(record.request_body)}`)
  return { command: parts.join(" \\\n  ") }
}

/** Matches text anywhere in a capture: address, visitor, headers and bodies. */
export function captureMatcher(text: string): (record: Capture) => boolean {
  if (!text) return () => true
  const wanted = new RegExp(text.replace(/[.*+?^${}()|[\]\\]/g, "\\$&"), "i")
  const inHeaders = (headers: Headers | null) =>
    Object.entries(headers ?? {}).some(([name, values]) => values.some((value) => wanted.test(`${name}: ${value}`)))
  return (record) =>
    wanted.test(`${record.method} ${record.url} ${record.response_status || ""}`) ||
    inHeaders(record.request_headers) ||
    inHeaders(record.response_headers) ||
    (record.request_body_encoding !== "base64" && wanted.test(record.request_body ?? "")) ||
    (record.response_body_encoding !== "base64" && wanted.test(record.response_body ?? ""))
}

/** The headers a person can edit, one "Name: value" per line. */
export const headerLines = (headers: Headers | null) =>
  Object.entries(headers ?? {})
    .filter(([name]) => !fixedHeader(name))
    .sort(([a], [b]) => a.localeCompare(b))
    .flatMap(([name, values]) => values.map((value) => `${name}: ${value}`))
    .join("\n")

/** What changed between the captured headers and the edited lines: changed ones in full, removed ones empty. */
export function headerEdits(headers: Headers | null, lines: string): Record<string, string[]> {
  const wanted = new Map<string, { name: string; values: string[] }>()
  for (const line of lines.split("\n")) {
    if (!line.trim()) continue
    const colon = line.indexOf(":")
    const name = line.slice(0, colon).trim()
    if (colon < 1 || !/^[!#$%&'*+.^_`|~0-9a-z-]+$/i.test(name))
      throw new Error(`“${line.trim().slice(0, 60)}” isn’t a header. Write “Name: value”.`)
    if (fixedHeader(name)) throw new Error(`${name} is set by Paperboat and can’t be changed.`)
    const entry = wanted.get(name.toLowerCase()) ?? { name, values: [] }
    entry.values.push(line.slice(colon + 1).trim())
    wanted.set(name.toLowerCase(), entry)
  }
  const edits: Record<string, string[]> = {}
  for (const [name, values] of Object.entries(headers ?? {})) {
    if (fixedHeader(name)) continue
    const now = wanted.get(name.toLowerCase())
    wanted.delete(name.toLowerCase())
    if (!now) edits[name] = []
    else if (now.values.join("\n") !== values.map((value) => value.trim()).join("\n")) edits[name] = now.values
  }
  for (const { name, values } of wanted.values()) edits[name] = values
  return edits
}
