import type { Problem } from "@/lib/problems"

/** One entry of the bell as far as reading it goes: a notice or a problem. */
export type BellMark = { key: string; since: string; level: Problem["level"] }

const seriousness = { later: 0, today: 1, now: 2 }

/** Read until it starts again later or becomes more serious than when it was marked. */
export function isRead(entry: BellMark, marks: BellMark[]): boolean {
  const mark = marks.find((m) => m.key === entry.key)
  return (
    mark !== undefined &&
    Date.parse(entry.since) <= Date.parse(mark.since) &&
    seriousness[entry.level] <= seriousness[mark.level]
  )
}

/** The marks after `read` was read: one for every entry of `all` that is then read. */
export function marksAfter(all: BellMark[], marks: BellMark[], read: BellMark[]): BellMark[] {
  const keys = new Set(read.map((e) => e.key))
  return all.filter((e) => keys.has(e.key) || isRead(e, marks))
}
