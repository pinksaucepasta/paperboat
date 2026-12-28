import { expect, test } from "bun:test"
import { portList, regionState, regionStateLabel, type ServerPort } from "./selfhost"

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

test("a protocol's ports are listed ascending, with neighbours joined into one range", () => {
  const ports = (...list: string[]) => list.map((ports): ServerPort => ({ protocol: "udp", ports, use: "relay" }))
  expect(portList(ports("443", "10000-59999", "7275", "7273", "7274"))).toBe("443, 7273-7275, 10000-59999")
  expect(portList(ports("7277", "443", "80", "7272", "7274", "10000-59999"))).toBe(
    "80, 443, 7272, 7274, 7277, 10000-59999",
  )
  expect(portList(ports("443", "443"))).toBe("443")
  expect(portList(ports("9999", "10000-59999", "20000"))).toBe("9999-59999")
  expect(portList([])).toBe("")
})
