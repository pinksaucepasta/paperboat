import { expect, test } from "bun:test"
import {
  mainCommand,
  serversOf,
  stateOf,
  updateOf,
  validServerNumber,
  type Node,
  type SelfhostServer,
} from "@/lib/servers"

const node = (over: Partial<Node>): Node =>
  ({
    id: "n",
    region_id: "eu",
    endpoint_host: "eu-helsinki-1.example.test",
    roles: ["edge"],
    state: "active",
    ready: true,
    carriers: 0,
    bytes_month: 0,
    revision: 1,
    drained: over.state === "draining",
    ...over,
  }) as Node
const server = (over: Partial<SelfhostServer>): SelfhostServer =>
  ({
    server_id: "s",
    name: "Helsinki 1",
    address: "203.0.113.7",
    tunnels: { on: true, ready: true },
    relay: { on: true, ready: true },
    node_ids: ["relay", "edge"],
    ...over,
  }) as SelfhostServer

test("a server's two nodes are one row under its name, and nodes of no server share a row by address", () => {
  const rows = serversOf(
    [node({ id: "relay" }), node({ id: "edge" }), node({ id: "x", endpoint_host: "eu-oslo-1.example.test" })],
    [server({})],
  )
  expect(rows.map((r) => [r.name, r.nodes.length, Boolean(r.server)])).toEqual([
    ["eu-oslo-1.example.test", 1, false],
    ["Helsinki 1", 2, true],
  ])
})

test("a server's state is that of its worst job, taking it out is not being down, and a job switched off does not count", () => {
  const state = (nodes: Partial<Node>[], own?: Partial<SelfhostServer>) =>
    stateOf({ key: "h", host: "h", name: "h", nodes: nodes.map(node), server: own && server(own) })
  expect(state([])).toBe("adding")
  expect(state([{}, {}])).toBe("running")
  expect(state([{}, { ready: false, state: "offline" }])).toBe("down")
  expect(state([{}, { in_rotation: false }])).toBe("busy")
  expect(state([{ state: "draining", carriers: 3 }, { state: "draining" }])).toBe("emptying")
  expect(state([{ state: "draining" }, { state: "draining" }])).toBe("out")
  expect(state([{ ready: false, state: "offline", drained: true }])).toBe("out")
  expect(
    state([
      { ready: false, state: "offline" },
      { ready: false, state: "offline" },
    ]),
  ).toBe("down")
  expect(
    state([{ roles: ["relay"] }, { state: "draining", ready: false }], { tunnels: { on: false, ready: false } }),
  ).toBe("running")
  expect(
    state([{ state: "draining" }], { tunnels: { on: false, ready: false }, relay: { on: false, ready: false } }),
  ).toBe("off")
})

test("an update says how it goes, and that it went back", () => {
  const of = (over: Partial<SelfhostServer>) =>
    updateOf({ key: "h", host: "h", name: "h", nodes: [node({ version: "1" })], server: server(over) })
  const update = (state: string) =>
    ({ id: "u", target_version: "2", state, updated_at: "" }) as SelfhostServer["update"]
  expect(of({}).note).toBeUndefined()
  expect(of({ update_available: "2" })).toMatchObject({ available: "2", note: "2 is out", running: false })
  expect(of({ update: update("downloading") })).toMatchObject({ running: true, note: "Updating to 2: downloading" })
  expect(of({ update: update("rolled_back") })).toMatchObject({ bad: true, note: "Update to 2 was undone" })
})

test("the command for another server of the control plane", () => {
  expect(mainCommand("hel", "2", "s.example.test")).toBe(
    "paperboat-server enroll-node -region hel -instance slot-02 -host s.example.test -config-out /etc/paperboat/node.json",
  )
})

test("a server number is a whole number from 1 to 64", () => {
  for (const good of ["1", "01", "9", "10", "64"]) expect(validServerNumber(good)).toBe(true)
  for (const bad of ["", "0", "00", "65", "99", "001", "-1", "1.5", "a"]) expect(validServerNumber(bad)).toBe(false)
})
