import { test } from "node:test"
import assert from "node:assert/strict"
import { decideComponent, decideUnit, type Sample, type Series } from "../lib/decide.ts"

const NOW = 10_000_000
const SLOW = 2000
// minutes ago -> sample; pattern is oldest first, "." pass, "x" fail, "s" slow pass
function series(vantage: string, pattern: string, newestAgoMs = 5000): Series {
  const samples: Sample[] = [...pattern].map((c, i, all) => ({
    ts: NOW - newestAgoMs - (all.length - 1 - i) * 60_000,
    ok: c !== "x",
    ms: c === "s" ? 5000 : 100,
  }))
  return { vantage, samples }
}
const decide = (prev: "operational" | "degraded" | "major" | "delayed", s: Series) =>
  decideUnit(prev, NOW, s, SLOW).state

test("red needs three failed checks in a row; two are not enough", () => {
  assert.equal(decide("operational", series("cloudflare", "..xxx")), "major")
  assert.equal(decide("operational", series("cloudflare", "...xx")), "operational")
})
test("failures that are not consecutive samples do not count", () => {
  assert.equal(decide("operational", series("cloudflare", "x.x.x")), "operational")
})
test("latency over the threshold three times is degraded, never red", () => {
  assert.equal(decide("operational", series("cloudflare", "sss")), "degraded")
  assert.equal(decide("operational", series("cloudflare", "ss")), "operational")
})
test("a vantage with no result for 3 minutes is delayed, never green or red", () => {
  assert.equal(decide("operational", series("cloudflare", ".....", 200_000)), "delayed")
  assert.equal(decide("operational", series("cloudflare", "xxx", 200_000)), "delayed")
  assert.equal(decideUnit("operational", NOW, { vantage: "cloudflare", samples: [] }, SLOW).state, "delayed")
})
test("red stays until five passes in a row", () => {
  assert.equal(decide("major", series("cloudflare", "xxx....")), "degraded")
  assert.equal(decide("major", series("cloudflare", "xxx.....")), "operational")
})
test("degraded needs five passes too", () => {
  assert.equal(decide("degraded", series("cloudflare", "ssss.")), "degraded")
  assert.equal(decide("degraded", series("cloudflare", ".....")), "operational")
})
test("a delayed unit is green only after five passes; unconfirmed data leaves it delayed", () => {
  assert.equal(decide("delayed", series("cloudflare", ".....")), "operational")
  assert.equal(decide("delayed", series("cloudflare", "x")), "delayed")
  assert.equal(decide("delayed", series("cloudflare", "...")), "delayed")
  assert.equal(decide("delayed", series("cloudflare", "xxx")), "major")
})
test("component: all units down is major, some down is degraded", () => {
  assert.equal(decideComponent(["major", "major"]), "major")
  assert.equal(decideComponent(["major", "operational"]), "degraded")
  assert.equal(decideComponent(["degraded", "operational"]), "degraded")
  assert.equal(decideComponent(["operational", "delayed"]), "delayed")
  assert.equal(decideComponent(["major", "delayed"]), "degraded")
  assert.equal(decideComponent(["operational", "operational"]), "operational")
  assert.equal(decideComponent([]), "delayed")
})
