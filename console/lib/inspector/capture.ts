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

/** The status the visitor got: 502 when the service didn’t answer, 0 for a private connection. */
export const statusOf = (record: Capture) =>
  record.response_status || (record.error_code === "opaque_native_connection" ? 0 : 502)

/** Every header as a line, in one order; what two captures' headers are compared by. */
export const allHeaderLines = (headers: Headers | null) =>
  Object.keys(headers ?? {})
    .sort()
    .flatMap((name) => headers![name].map((value) => `${name}: ${value}`))

/** The list with each replay directly above the request it repeats, where that one stands (newest first, like `records`). */
export function withReplays(records: Capture[]): { record: Capture; under: boolean }[] {
  const byId = new Map(records.map((record) => [record.id, record]))
  const originalOf = (record: Capture) => {
    let found = record
    // Bounded: a replay's original is always older, but the records come from outside.
    for (let steps = 0; found.replay_of && steps < records.length; steps++) {
      const next = byId.get(found.replay_of)
      if (!next) break
      found = next
    }
    return found
  }
  const replays = new Map<string, Capture[]>()
  const originals: Capture[] = []
  for (const record of records) {
    const original = originalOf(record)
    if (original === record) originals.push(record)
    else replays.set(original.id, [...(replays.get(original.id) ?? []), record])
  }
  return originals.flatMap((record) => [
    ...(replays.get(record.id) ?? []).map((replay) => ({ record: replay, under: true })),
    { record, under: false },
  ])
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
