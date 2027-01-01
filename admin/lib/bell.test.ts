import { expect, test } from "bun:test"
import { isRead, marksAfter, type BellMark } from "@/lib/bell"

const entry = (key: string, minute: number, level: BellMark["level"] = "later"): BellMark => ({
  key,
  since: `2027-01-01T10:0${minute}:00Z`,
  level,
})

test("read until it starts again or gets worse", () => {
  const marks = [entry("disk", 1, "today")]
  expect(isRead(entry("disk", 1, "today"), marks)).toBe(true)
  expect(isRead(entry("disk", 1, "later"), marks)).toBe(true)
  expect(isRead(entry("disk", 1, "now"), marks)).toBe(false)
  expect(isRead(entry("disk", 2, "today"), marks)).toBe(false)
  expect(isRead(entry("other", 1), marks)).toBe(false)
  // One of several went away: the newest start moved back.
  expect(isRead(entry("disk", 0, "today"), marks)).toBe(true)
})

test("marking keeps what is read and drops what is gone", () => {
  const all = [entry("a", 1), entry("b", 1), entry("c", 1)]
  const marks = [entry("a", 1), entry("gone", 1)]
  expect(marksAfter(all, marks, [all[1]]).map((m) => m.key)).toEqual(["a", "b"])
})
