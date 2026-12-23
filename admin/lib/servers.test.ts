import { expect, test } from "bun:test"
import { installCommand, mainCommand, serverLabel, serversOf, stateOf, updateOf, type Installation, type Node } from "@/lib/servers"

const node = (over: Partial<Node>): Node => ({ id: "n", region_id: "eu", endpoint_host: "eu-helsinki-1.example.test", state: "active", ready: true, carriers: 0, bytes_month: 0, revision: 1, ...over }) as Node
const installation = (over: Partial<Installation>): Installation => ({ installation_id: "i", node_id: "n", endpoint_host: "eu-helsinki-1.example.test", name: "helsinki-1", ready: true, ...over }) as Installation

test("the two jobs of one server are one row, named after its city", () => {
  const servers = serversOf([node({ id: "relay", site: "Helsinki" }), node({ id: "edge", site: "Helsinki" }), node({ id: "x", endpoint_host: "eu-oslo-1.example.test" })], [installation({ node_id: "relay" }), installation({ node_id: "edge" })])
  expect(servers.map((s) => [s.name, s.nodes.length, s.installations.length])).toEqual([
    ["eu-oslo-1.example.test", 1, 0],
    ["Helsinki", 2, 2],
  ])
})

test("a server's state is that of its worst job, and taking it out is not being down", () => {
  const state = (...nodes: Partial<Node>[]) => stateOf({ host: "h", name: "h", nodes: nodes.map(node), installations: [] })
  expect(state()).toBe("adding")
  expect(state({}, {})).toBe("running")
  expect(state({}, { ready: false, state: "offline" })).toBe("down")
  expect(state({}, { in_rotation: false })).toBe("busy")
  expect(state({ state: "draining", carriers: 3 }, { state: "draining" })).toBe("emptying")
  expect(state({ state: "draining" }, { state: "draining" })).toBe("out")
  expect(state({ ready: false, state: "offline" }, { ready: false, state: "offline" })).toBe("down")
})

test("an update says how it goes, and that it went back", () => {
  const of = (over: Partial<Installation>) => updateOf({ host: "h", name: "h", nodes: [node({ version: "1" })], installations: [installation(over)] })
  const update = (state: string) => ({ id: "u", target_version: "2", state, updated_at: "" }) as Installation["update"]
  expect(of({}).note).toBeUndefined()
  expect(of({ update_available: "2" })).toMatchObject({ available: "2", note: "2 is out", running: false })
  expect(of({ update: update("downloading") })).toMatchObject({ running: true, note: "Updating to 2: downloading" })
  expect(of({ update: update("rolled_back") })).toMatchObject({ bad: true, note: "Update to 2 was undone" })
})

test("a new server gets the next free name of its city, and one command that installs both jobs", () => {
  const servers = serversOf([node({})], [])
  expect(serverLabel("eu", "Helsinki", servers)).toBe("helsinki-2")
  expect(serverLabel("eu", "São Paulo", servers)).toBe("sao-paulo-1")
  expect(serverLabel("eu", " ", servers)).toBe("")
  const options = { installer_url: "https://get.example.test/selfhost", node_domain: "example.test", server_flags: ["--preview-domain", "p.example.test"], claim_port: 1, inbound: { relay: [], edge: [], both: [] } }
  expect(installCommand(options, "eu", "helsinki-2")).toBe("curl -fsSL https://get.example.test/selfhost | sh -s -- --both --endpoint-host eu-helsinki-2.example.test --region eu --name helsinki-2 --preview-domain p.example.test")
  expect(installCommand({ ...options, version: "2026.12.24.1" }, "eu", "helsinki-2")).toContain("/selfhost | PB_VERSION=2026.12.24.1 sh -s -- --both")
  expect(mainCommand("hel", "2", "s.example.test")).toBe("paperboat-server enroll-node -region hel -instance slot-02 -host s.example.test -config-out /etc/paperboat/node.json")
})
