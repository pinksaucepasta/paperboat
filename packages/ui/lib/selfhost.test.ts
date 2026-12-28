import { expect, test } from "bun:test"
import { regionState, regionStateLabel } from "./selfhost"

test("a region without nodes is no_nodes and labelled No nodes, never ready or degraded", () => {
  expect(regionState({ total: 0, ready: 0 })).toBe("no_nodes")
  expect(regionState({ enabled: true, total: 0, ready: 0 })).toBe("no_nodes")
  expect(regionStateLabel[regionState({ total: 0, ready: 0 })]).toBe("No nodes")
})

test("a disabled region is off even without nodes", () => {
  expect(regionState({ enabled: false, total: 0, ready: 0 })).toBe("off")
  expect(regionState({ enabled: false, total: 2, ready: 2 })).toBe("off")
})

test("a region with nodes reports ready, degraded or not_ready", () => {
  expect(regionState({ total: 2, ready: 2 })).toBe("ready")
  expect(regionState({ total: 3, ready: 2 })).toBe("degraded")
  expect(regionState({ total: 2, ready: 0 })).toBe("not_ready")
})
