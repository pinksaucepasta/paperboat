const units = ["B", "KB", "MB", "GB", "TB", "PB"]

export function formatBytes(bytes: number): string {
  let value = bytes
  let unit = 0
  while (value >= 1000 && unit < units.length - 1) {
    value /= 1000
    unit++
  }
  const digits = unit === 0 || value >= 100 ? 0 : 1
  return `${value.toFixed(digits)} ${units[unit]}`
}

const relative = new Intl.RelativeTimeFormat("en", { numeric: "auto" })
const steps: [Intl.RelativeTimeFormatUnit, number][] = [
  ["year", 31_536_000],
  ["month", 2_592_000],
  ["week", 604_800],
  ["day", 86_400],
  ["hour", 3_600],
  ["minute", 60],
]

/** "3 minutes ago" from `now`. In components use `useTimeFormat` (it supplies a hydration-safe now). */
export function formatRelative(iso: string, now: number): string {
  // useNow() is 0 until hydration: no clock yet, so the stable form.
  if (!now) return formatStable(iso)
  const seconds = Math.round((new Date(iso).getTime() - now) / 1000)
  for (const [unit, size] of steps) {
    if (Math.abs(seconds) >= size) return relative.format(Math.round(seconds / size), unit)
  }
  return "just now"
}

/*
 * Timestamps arrive from the server in UTC. They are shown in the viewer's own time zone with
 * the zone named (as Tailscale and NetBird do), and the exact UTC instant is one hover away.
 */
const dateTime = new Intl.DateTimeFormat(undefined, {
  dateStyle: "medium",
  timeStyle: "short",
})
const zone = new Intl.DateTimeFormat(undefined, { timeZoneName: "short" })
const exactLocal = new Intl.DateTimeFormat(undefined, {
  dateStyle: "medium",
  timeStyle: "long",
})
const exactUtc = new Intl.DateTimeFormat(undefined, {
  dateStyle: "medium",
  timeStyle: "long",
  timeZone: "UTC",
})

/** Dates in the viewer's locale and zone, by purpose. */
const dateStyles = {
  /** Oct 22 */
  day: { month: "short", day: "numeric" },
  /** Oct 22, 2026 */
  date: { year: "numeric", month: "short", day: "numeric" },
  /** Thursday, October 22 */
  weekday: { weekday: "long", month: "long", day: "numeric" },
  /** 7:34 PM */
  time: { hour: "numeric", minute: "2-digit" },
  /** 19:34:05, for request logs */
  seconds: { hour: "2-digit", minute: "2-digit", second: "2-digit", hour12: false },
  /** Oct 22, 19:34:05, where only the second tells two apart */
  moment: { month: "short", day: "numeric", hour: "2-digit", minute: "2-digit", second: "2-digit", hour12: false },
  /** Oct 22, 2026, 7:34:05 PM, for a log line's details */
  second: { dateStyle: "medium", timeStyle: "medium" },
  /** 7 PM */
  hour: { hour: "numeric" },
  /** October 2026 */
  month: { month: "long", year: "numeric" },
} satisfies Record<string, Intl.DateTimeFormatOptions>
export type DateStyle = keyof typeof dateStyles
const dateFormatters = Object.fromEntries(
  Object.entries(dateStyles).map(([style, options]) => [style, new Intl.DateTimeFormat(undefined, options)]),
) as Record<DateStyle, Intl.DateTimeFormat>

/** The viewer's time zone and locale, known to the server from a cookie and Accept-Language. */
export type Viewer = { zone: string; locale: string }

const viewerFormatters = new Map<string, Intl.DateTimeFormat>()
/** A formatter in the viewer's zone and locale, so the server and the browser write the same text. */
function inViewer(viewer: Viewer, options: Intl.DateTimeFormatOptions, key: string): Intl.DateTimeFormat {
  const id = `${viewer.locale}|${viewer.zone}|${key}`
  let format = viewerFormatters.get(id)
  if (!format)
    viewerFormatters.set(id, (format = new Intl.DateTimeFormat(viewer.locale, { ...options, timeZone: viewer.zone })))
  return format
}

/** A date in the viewer's locale and zone. In components use `useTimeFormat().date`. */
export function formatDate(iso: string, style: DateStyle, viewer?: Viewer): string {
  return (viewer ? inViewer(viewer, dateStyles[style], style) : dateFormatters[style]).format(new Date(iso))
}

/** The same date in a form that needs no locale or zone (UTC), for the first render. */
export function formatDateStable(iso: string, style: DateStyle): string {
  const date = new Date(iso)
  if (Number.isNaN(date.getTime())) return ""
  const text = date.toISOString()
  if (style === "time") return `${text.slice(11, 16)} UTC`
  if (style === "seconds") return `${text.slice(11, 19)} UTC`
  if (style === "moment" || style === "second") return `${text.slice(0, 10)} ${text.slice(11, 19)} UTC`
  if (style === "hour") return `${text.slice(11, 13)}:00 UTC`
  if (style === "month") return text.slice(0, 7)
  return text.slice(0, 10)
}

/**
 * "2026-08-31 23:56 UTC": the same on the server and every browser, for the first render before
 * the viewer's clock, zone and locale may be used (they differ between server and browser).
 */
export function formatStable(iso: string): string {
  const date = new Date(iso)
  return Number.isNaN(date.getTime()) ? "" : `${date.toISOString().slice(0, 16).replace("T", " ")} UTC`
}

/** "Aug 31, 2026, 5:26 AM GMT+5:30" in the viewer's zone. */
export function formatDateTime(iso: string, viewer?: Viewer): string {
  const date = new Date(iso)
  const zoneFormat = viewer ? inViewer(viewer, { timeZoneName: "short" }, "zone") : zone
  const format = viewer ? inViewer(viewer, { dateStyle: "medium", timeStyle: "short" }, "dateTime") : dateTime
  const name = zoneFormat.formatToParts(date).find((part) => part.type === "timeZoneName")?.value
  return name ? `${format.format(date)} ${name}` : format.format(date)
}

/**
 * A viewer from a cookie's zone and an Accept-Language header, or undefined without a usable locale.
 * Without the zone cookie (a first visit, before the browser has set it) the zone is UTC, so the
 * date reads the same on the server and after hydration; the next load uses the real zone.
 */
export function viewerFrom(zone: string | undefined, acceptLanguage: string | null): Viewer | undefined {
  const locale = acceptLanguage?.split(",")[0]?.split(";")[0]?.trim()
  if (!locale) return undefined
  zone ||= "UTC"
  try {
    // Both throw a RangeError when invalid; supportedLocalesOf also rejects unknown tags.
    new Intl.DateTimeFormat("en", { timeZone: zone })
    const [supported] = Intl.DateTimeFormat.supportedLocalesOf([locale])
    return supported ? { zone, locale: supported } : undefined
  } catch {
    return undefined
  }
}

/** Both exact forms, for a tooltip: local with zone, then UTC. */
export function formatExact(iso: string): { local: string; utc: string } {
  const date = new Date(iso)
  return { local: exactLocal.format(date), utc: exactUtc.format(date) }
}

/** The instant a `datetime-local` value names in `timeZone` (the browser's zone when omitted). */
function localDateTime(value: string | undefined, timeZone?: string): Date | undefined {
  const match = value?.match(/^(\d{4})-(\d{2})-(\d{2})T(\d{2}):(\d{2})(?::(\d{2}))?$/)
  if (!match) return undefined
  if (!timeZone) {
    const at = new Date(value!)
    return Number.isNaN(at.getTime()) ? undefined : at
  }
  const [, y, mo, d, h, mi, s = "0"] = match
  const wall = Date.UTC(+y, +mo - 1, +d, +h, +mi, +s)
  const parts = new Intl.DateTimeFormat("en-US", {
    timeZone,
    year: "numeric",
    month: "2-digit",
    day: "2-digit",
    hour: "2-digit",
    minute: "2-digit",
    second: "2-digit",
    hourCycle: "h23",
  })
  const offsetMs = (instant: number) => {
    const p = Object.fromEntries(parts.formatToParts(new Date(instant)).map((part) => [part.type, part.value]))
    return Date.UTC(+p.year, +p.month - 1, +p.day, +p.hour, +p.minute, +p.second) - instant
  }
  const guess = wall - offsetMs(wall)
  return new Date(wall - offsetMs(guess))
}

function formatUtcOffset(raw: string | undefined): string {
  const match = raw?.match(/^GMT([+-])(\d{2}):(\d{2})$/)
  if (!match) return "UTC+0"
  const [, sign, h, m] = match
  const hours = Number(h)
  if (hours === 0 && m === "00") return "UTC+0"
  return `UTC${sign}${hours}${m === "00" ? "" : `:${m}`}`
}

/** "Your time (IST, UTC+5:30)" for a `datetime-local` value (falling back to `now` when empty). */
export function formatTimeZoneHint(value: string | undefined, now: number, timeZone?: string, locale?: string): string {
  const date = localDateTime(value, timeZone) ?? new Date(now)
  const name = new Intl.DateTimeFormat(locale, { timeZone, timeZoneName: "short" })
    .formatToParts(date)
    .find((part) => part.type === "timeZoneName")?.value
  const rawOffset = new Intl.DateTimeFormat("en-US", { timeZone, timeZoneName: "longOffset" })
    .formatToParts(date)
    .find((part) => part.type === "timeZoneName")?.value
  const offset = formatUtcOffset(rawOffset)
  if (name === "UTC" && offset === "UTC+0") return "Your time (UTC)"
  if (!name || /^(?:GMT|UTC)(?:[+-]\d|$)/.test(name)) return `Your time (${offset})`
  return `Your time (${name}, ${offset})`
}

const platforms: Record<string, string> = {
  darwin: "macOS",
  macos: "macOS",
  linux: "Linux",
  windows: "Windows",
  freebsd: "FreeBSD",
  android: "Android",
}

export function formatPlatform(platform: string): string {
  return platforms[platform.toLowerCase()] ?? platform
}

/** "1 variable", "3 variables". */
export const count = (n: number, one: string, many: string) => `${formatCount(n)} ${n === 1 ? one : many}`

/** "12,480". */
export const formatCount = (n: number) => n.toLocaleString("en-US")

/** The text with a capital to start with. */
export const capital = (text: string) => text.charAt(0).toUpperCase() + text.slice(1)

/** A name as an ID: "Acme Inc." is acme-inc. */
export const slug = (text: string) =>
  text
    .normalize("NFKD")
    .replaceAll(/\p{M}/gu, "")
    .toLowerCase()
    .replaceAll(/[^a-z0-9]+/g, "-")
    .replaceAll(/^-+|-+$/g, "")
