import { pathOf, statusOf } from "@/lib/inspector/capture"
import type { Capture } from "@/lib/inspector/feed"

/**
 * The search field's language, the same as `pb tunnel inspect --filter` (cli/cmd/pb/inspect_filter.go; both are held to
 * cli/cmd/pb/testdata/inspector_shared.json): `status:5xx method:post path:/hooks header:name=value after:15m before:10:30`,
 * all of which must match. Everything else is one piece of text, looked for in the address, headers and bodies.
 */
const filters = /(^|\s)(status|method|path|header|after|before):((?:[^\s"]|"[^"]*")+)/gi

type Test = (record: Capture) => boolean

const has = (text: string, part: string) => text.toLowerCase().includes(part.toLowerCase())

const inHeaders = (record: Capture, test: (name: string, value: string) => boolean) =>
  [record.request_headers, record.response_headers].some((headers) =>
    Object.entries(headers ?? {}).some(([name, values]) => values.some((value) => test(name, value))),
  )

const ages: Record<string, number> = { s: 1_000, m: 60_000, h: 3_600_000, d: 86_400_000 }

/** `15m` ago, `10:30` (of today, in this browser's zone), or a date with an optional time. */
function moment(value: string, now: number): { at: number; clock: boolean } | undefined {
  const age = /^(\d{1,6})([smhd])$/i.exec(value)
  if (age) return { at: now - Number(age[1]) * ages[age[2].toLowerCase()], clock: false }
  const clock = /^(\d{1,2}):(\d{2})(?::(\d{2}))?$/.exec(value)
  if (clock) {
    const [hour, minute, second] = [Number(clock[1]), Number(clock[2]), Number(clock[3] ?? 0)]
    if (hour > 23 || minute > 59 || second > 59) return undefined
    return { at: new Date(now).setHours(hour, minute, second, 0), clock: true }
  }
  if (!/^\d{4}-\d{2}-\d{2}(T\d{2}:\d{2}(:\d{2}(\.\d+)?)?(Z|[+-]\d{2}:\d{2})?)?$/i.test(value)) return undefined
  const at = Date.parse(value.length > 10 ? value.toUpperCase() : `${value}T00:00`)
  return Number.isNaN(at) ? undefined : { at, clock: false }
}

const dayLater = (at: number, days: number) => {
  const date = new Date(at)
  return date.setDate(date.getDate() + days)
}

function testOf(key: string, value: string): Test | undefined {
  if (key === "status") {
    if (/^none$/i.test(value)) return (record) => !record.response_status && statusOf(record) > 0
    if (/^[1-5]xx$/i.test(value)) return (record) => Math.floor(statusOf(record) / 100) === Number(value[0])
    return /^\d{3}$/.test(value) ? (record) => statusOf(record) === Number(value) : undefined
  }
  if (key === "method") return (record) => record.method.toLowerCase() === value.toLowerCase()
  if (key === "path") return (record) => has(pathOf(record.url), value)
  const [name, ...rest] = value.split("=")
  const wanted = rest.join("=")
  return name
    ? (record) => inHeaders(record, (each, text) => each.toLowerCase() === name.toLowerCase() && has(text, wanted))
    : undefined
}

/** What the text asks for. A filter whose value makes no sense (yet) is searched for as text, like any other word. */
export function captureMatcher(text: string, now: number): Test {
  const tests: Test[] = []
  const times: { after: boolean; at: number; clock: boolean }[] = []
  const words = text
    .replace(filters, (all, _lead, key: string, quoted: string) => {
      const [name, value] = [key.toLowerCase(), quoted.replaceAll('"', "")]
      if (name === "after" || name === "before") {
        const time = moment(value, now)
        if (!time) return all
        times.push({ after: name === "after", ...time })
        return ""
      }
      const test = testOf(name, value)
      if (!test) return all
      tests.push(test)
      return ""
    })
    .trim()
  // A time of day is the last one that passed, and the end of a range comes after its start (23:50 to 00:10).
  let from = -Infinity
  let yesterday = false
  for (const time of times.filter((each) => each.after)) {
    const passed = time.clock && time.at > now ? dayLater(time.at, -1) : time.at
    if (passed <= from) continue
    from = passed
    yesterday = passed !== time.at
  }
  if (from > -Infinity) tests.push((record) => Date.parse(record.started_at) >= from)
  for (const time of times.filter((each) => !each.after)) {
    const sameDay = time.clock && yesterday ? dayLater(time.at, -1) : time.at
    const until = time.clock && sameDay <= from ? dayLater(sameDay, 1) : sameDay
    tests.push((record) => Date.parse(record.started_at) < until)
  }
  if (words) {
    // Literal, and faster over many long bodies than lower-casing each of them.
    const wanted = new RegExp(words.replace(/[.*+?^${}()|[\]\\]/g, "\\$&"), "i")
    tests.push(
      (record) =>
        wanted.test(`${record.method} ${record.url} ${record.response_status || ""}`) ||
        inHeaders(record, (name, value) => wanted.test(`${name}: ${value}`)) ||
        (record.request_body_encoding !== "base64" && wanted.test(record.request_body ?? "")) ||
        (record.response_body_encoding !== "base64" && wanted.test(record.response_body ?? "")),
    )
  }
  return (record) => tests.every((test) => test(record))
}

/** One completion: the whole field's text once it is taken, and what the list shows. */
export type Completion = { value: string; label: string; detail?: string }

const keys: [key: string, detail: string][] = [
  ["status:", "5xx, 404, none"],
  ["method:", "post"],
  ["path:", "/hooks"],
  ["header:", "name=value"],
  ["after:", "15m, 10:30"],
  ["before:", "15m, 10:30"],
]
const ago = [
  ["5m", "5 minutes ago"],
  ["15m", "15 minutes ago"],
  ["1h", "1 hour ago"],
  ["6h", "6 hours ago"],
]
const MOST = 8

const distinct = (values: string[]) => [...new Set(values)]

/** What the filter being typed at the end of the field can go on with; its values come from the requests listed. */
export function completions(text: string, records: Capture[]): Completion[] {
  const typed = /\S*$/.exec(text)![0]
  const before = text.slice(0, text.length - typed.length)
  const colon = typed.indexOf(":")
  if (colon < 0)
    return keys
      .filter(([key]) => key.startsWith(typed.toLowerCase()))
      .map(([key, detail]) => ({ value: before + key, label: key, detail }))
  const key = typed.slice(0, colon + 1).toLowerCase()
  const part = typed.slice(colon + 1).toLowerCase()
  const seen = (values: string[]) => distinct(values).map((value) => [value, ""])
  const offered: Record<string, () => string[][]> = {
    "status:": () => [
      ["2xx", "Answered"],
      ["3xx", "Redirected"],
      ["4xx", "Refused"],
      ["5xx", "Failed"],
      ["none", "No answer"],
      ...seen(
        records
          .map(statusOf)
          .filter(Boolean)
          .sort((a, b) => a - b)
          .map(String),
      ),
    ],
    "method:": () => seen(records.map((record) => record.method.toLowerCase())),
    "path:": () => seen(records.map((record) => pathOf(record.url).split("?")[0])),
    "header:": () =>
      seen(
        records
          .flatMap((record) => Object.keys({ ...record.request_headers, ...record.response_headers }))
          .map((name) => name.toLowerCase())
          .sort(),
      ),
    "after:": () => ago,
    "before:": () => ago,
  }
  return (offered[key]?.() ?? [])
    .filter(([value]) => value.toLowerCase().startsWith(part) && value.toLowerCase() !== part && !/[\s"]/.test(value))
    .slice(0, MOST)
    .map(([value, detail]) => ({ value: `${before}${key}${value} `, label: key + value, detail }))
}
