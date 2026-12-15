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
const decide = (prev: "operational" | "degraded" | "major" | "delayed", ...s: Series[]) => decideUnit(prev, NOW, s, SLOW).state

test("one vantage failing three times is not red", () => {
  assert.equal(decide("operational", series("vantage-a", "..xxx"), series("vantage-b", ".....")), "operational")
})
test("two vantages failing three in a row is red", () => {
  assert.equal(decide("operational", series("vantage-a", "..xxx"), series("vantage-b", "xxx")), "major")
})
test("two failures in a row are not enough", () => {
  assert.equal(decide("operational", series("vantage-a", "...xx"), series("vantage-b", "...xx")), "operational")
})
test("three failures from vantages that are not consecutive samples do not count", () => {
  assert.equal(decide("operational", series("vantage-a", "x.x.x"), series("vantage-b", "x.x.x")), "operational")
})
test("a vantage with no result for 3 minutes does not count towards red, and its lone witness is degraded, not green", () => {
  assert.equal(decide("operational", series("vantage-a", "xxx"), series("vantage-b", "xxx", 200_000)), "degraded")
  assert.equal(decide("operational", series("vantage-a", "....."), series("vantage-b", "xxx", 200_000)), "operational")
})
test("latency over the threshold on two vantages is degraded", () => {
  assert.equal(decide("operational", series("vantage-a", "sss"), series("vantage-b", "sss")), "degraded")
})
test("one failing and one slow vantage is degraded, not red", () => {
  assert.equal(decide("operational", series("vantage-a", "xxx"), series("vantage-b", "sss")), "degraded")
})
test("all vantages stale is delayed, never green", () => {
  assert.equal(decide("operational", series("vantage-a", ".....", 200_000), series("vantage-b", ".....", 400_000)), "delayed")
  assert.equal(decide("operational"), "delayed")
})
test("red stays until five passes in a row on two vantages", () => {
  // four passes since the failures: not green yet
  assert.equal(decide("major", series("vantage-a", "xxx...."), series("vantage-b", "xxx....")), "degraded")
  assert.equal(decide("major", series("vantage-a", "xxx....."), series("vantage-b", "xxx.....")), "operational")
})
test("red recovering on one vantage only is not green", () => {
  assert.equal(decide("major", series("vantage-a", "....."), series("vantage-b", "xxx")), "degraded")
})
test("degraded needs five passes too", () => {
  assert.equal(decide("degraded", series("vantage-a", "ssss."), series("vantage-b", "ssss.")), "degraded")
  assert.equal(decide("degraded", series("vantage-a", "....."), series("vantage-b", ".....")), "operational")
})
test("a unit with one declared vantage: three or four failures are degraded, five in a row are red, five passes recover it", () => {
  assert.equal(decide("operational", series("device", "..xxx")), "degraded")
  assert.equal(decide("operational", series("device", ".xxxx")), "degraded")
  assert.equal(decide("operational", series("device", "xxxxx")), "major")
  assert.equal(decide("operational", series("device", "x.xxx")), "degraded") // not consecutive
  assert.equal(decide("major", series("device", "xxxxx.")), "degraded")
  assert.equal(decide("major", series("device", "xxxx.....")), "operational")
  assert.equal(decide("operational", series("device", "sssss")), "degraded") // slow is never red
  assert.equal(decide("operational", series("device", ".....", 200_000)), "delayed") // silent: unknown, never green or red
})
test("a unit with two declared vantages never falls back to one: the silent one keeps the other from making it red", () => {
  assert.equal(decide("operational", series("device", "xxxxx"), series("cloudflare", "xxx", 400_000)), "degraded")
  assert.equal(decide("operational", series("device", "xxx"), series("cloudflare", "xxx")), "major")
})
test("a delayed unit that returns healthy is green only after its first view is healthy", () => {
  assert.equal(decide("delayed", series("vantage-a", "....."), series("vantage-b", ".....")), "operational")
})
test("a delayed unit is not green on unconfirmed data: it stays delayed until five passes, or is degraded when a witness fails", () => {
  assert.equal(decide("delayed", series("vantage-a", "x"), series("vantage-b", "x")), "delayed")
  assert.equal(decide("delayed", series("vantage-a", "..."), series("vantage-b", "...")), "delayed")
  assert.equal(decide("delayed", series("vantage-a", "xxx"), series("vantage-b", "xxx")), "major")
  assert.equal(decide("delayed", series("vantage-a", "xxx"), series("vantage-b", "xxx", 400_000)), "degraded")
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
