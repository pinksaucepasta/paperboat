// The footer's status line is never green without fresh, readable data: `bun run check:status` (no build needed).
import assert from "node:assert/strict"
import { STALE_MS, statusLine } from "../src/status.ts"

const now = Date.parse("2026-12-22T12:00:00Z")
const answer = (indicator, age = 0) => ({
  page: { updated_at: new Date(now - age).toISOString() },
  status: { indicator },
})
const tone = (body) => statusLine(body, now).tone

assert.deepEqual(statusLine(answer("none"), now), { tone: "ok", text: "All systems afloat" })
assert.equal(tone(answer("none", STALE_MS)), "ok")
for (const indicator of ["minor", "maintenance"]) assert.equal(tone(answer(indicator)), "warn")
for (const indicator of ["major", "critical"]) assert.equal(tone(answer(indicator)), "down")
for (const body of [
  null,
  undefined,
  {},
  "",
  [],
  answer("none", STALE_MS + 1),
  answer("none", -STALE_MS - 1),
  answer("major", STALE_MS + 1),
  answer("something new"),
  answer("toString"),
  answer(undefined),
  { status: { indicator: "none" } },
  { page: { updated_at: "x" }, status: { indicator: "none" } },
])
  assert.equal(tone(body), "unknown", JSON.stringify(body))
console.log("status line: ok")
