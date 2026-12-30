import { afterEach, beforeEach, expect, test } from "bun:test"
import { lockVault, vaultCrypto } from "@/lib/envvault/crypto"
import { copyTo, loadVariables, usedOn } from "@/lib/envvault/places"
import { saveVariables, type EnvScope, type Variable } from "@/lib/envvault/vault"
import { sampleFor } from "@/lib/api-sample"

const all: EnvScope = { kind: "personal", owner: "me", machine: "", workspace: "acme" }
const web: EnvScope = { ...all, machine: "web" }
const team: EnvScope = { ...all, kind: "team", owner: "acme" }
const record = (scope: EnvScope, id: string) => ({
  workspace_id: scope.workspace,
  owner_kind: scope.kind,
  owner_id: scope.owner,
  machine_id: scope.machine,
  record_id: id,
  document_id: `doc-${id}`,
  envelope: `sealed-${id}`,
  writer_public: "",
  key_epoch: 1,
  revision: 1,
  sequence: 1,
  deleted: false,
})
const variable = (name: string, scope: EnvScope): Variable => ({ name, scope, record: record(scope, name) })

test("a machine uses the closest value: its own, then all your machines, then the team", () => {
  const used = usedOn("web", [
    variable("A", team),
    variable("A", { ...web, machine: "db" }),
    variable("A", all),
    variable("A", web),
    variable("B", team),
    variable("C", { ...web, machine: "db" }),
  ])
  expect(used.map((entry) => [entry.variable.name, entry.variable.scope, entry.replaces.map((v) => v.scope)])).toEqual([
    ["A", web, [all, team]],
    ["B", team, []],
  ])
})

// The engine is a worker and the server a fetch; stand-ins record what each is asked.
const realFetch = globalThis.fetch
const realWorker = (globalThis as { Worker?: unknown }).Worker
let engine: Record<string, unknown>[]
let calls: string[]
let grants: unknown[]
class FakeWorker {
  onmessage?: (event: { data: { id: number; reply: string } }) => void
  postMessage({ id, request }: { id: number; request: string }) {
    const body = JSON.parse(request) as { action: string; records?: { record_id: string }[] }
    engine.push(body)
    const data = {
      "record-names": { names: body.records?.map((entry) => ({ name: entry.record_id })) },
      "records-write": { records: [{ expected_revision: 0, envelope: "sealed" }], names: ["A"] },
      "team-accept": { already_current: true },
    }[body.action]
    queueMicrotask(() => this.onmessage?.({ data: { id, reply: JSON.stringify({ data: data ?? {} }) } }))
  }
  terminate() {}
}
beforeEach(async () => {
  engine = []
  calls = []
  grants = []
  ;(globalThis as { Worker: unknown }).Worker = FakeWorker
  ;(globalThis as { addEventListener?: unknown }).addEventListener ??= () => {}
  globalThis.fetch = (async (input: string | URL, init?: RequestInit) => {
    const url = new URL(String(input), "http://console.example.test")
    const path = url.pathname.replace("/api/v1/", "")
    calls.push(`${init?.method ?? "GET"} ${path}`)
    const answer = (data: unknown) => Response.json({ data })
    if (path === "environment-vault") return answer(sampleFor("GET /v1/environment-vault"))
    if (path === "environment/records") return answer({ items: [record(all, "A"), record(team, "B")] })
    if (path === "environment/grants") return answer({ grants: grants.splice(0) })
    if (path === "environment/layers")
      return answer({ items: [], total: 0, pagination: { limit: 50, offset: 0, total: 0, next_offset: null } })
    if (path.endsWith("/records")) return answer({ items: [], sequence: 1 })
    if (path.startsWith("environment/scopes/")) {
      const [, , kind, owner] = path.split("/")
      return answer({
        key_epoch: 1,
        revision: 1,
        document_id: "anchor",
        envelope: "anchor",
        writer_public: "",
        workspace_id: "acme",
        owner_kind: kind,
        owner_id: owner,
        machine_id: url.searchParams.get("machine_id") ?? "",
      })
    }
    return answer({})
  }) as typeof fetch
  await vaultCrypto({ action: "unlock" })
  engine = []
})
afterEach(() => {
  lockVault()
  globalThis.fetch = realFetch
  ;(globalThis as { Worker?: unknown }).Worker = realWorker
})

test("the whole list is one read of the server and one call of the engine, whatever number of places it has", async () => {
  const list = await loadVariables("acme", false)
  expect(list.variables.map((entry) => [entry.name, entry.scope.kind])).toEqual([
    ["A", "personal"],
    ["B", "team"],
  ])
  expect(calls.sort()).toEqual(["GET environment-vault", "GET environment/records"])
  expect(engine.map((call) => call.action)).toEqual(["record-names"])
})

test("saving several variables is one write", async () => {
  await saveVariables(all, { text: "A=1\nB=2" }, true)
  expect(calls.filter((call) => call.startsWith("PUT"))).toEqual(["PUT environment/scopes/personal/me/records"])
  expect(engine.at(-1)).toMatchObject({ action: "records-write", text: "A=1\nB=2", windows_names: true, machine: "" })
})

test("a move seals the value for the new place first, then removes the old one; the page never holds it", async () => {
  await copyTo({ place: all, name: "A", record: record(all, "A") as Variable["record"] }, web, {
    move: true,
    windows: false,
  })
  const writes = engine.filter((call) => call.action === "records-write")
  expect(writes).toMatchObject([
    { machine: "web", copy: [{ record_id: "A" }] },
    { machine: "", deleted: true, values: [{ name: "A", value: "" }] },
  ])
})
