import { afterEach, beforeEach, expect, test } from "bun:test"
import { sampleFor } from "@/lib/api-sample"
import { lockVault, vaultCrypto } from "@/lib/envvault/crypto"
import { deliverMissing, retryDelivery } from "@/lib/envvault/deliver"

// The engine is a worker and the server a fetch; stand-ins that say who lacks a key and record who is given one.
const real = { fetch: globalThis.fetch, Worker: (globalThis as { Worker?: unknown }).Worker }
type Machine = { machine_id: string; recipient_account: string; team_owned: boolean }
let personal: Machine[]
let team: Machine[]
let sealed: string[]
let calls: string[]
let refuse: boolean
let role: string

const machine = (machine_id: string, recipient_account = "me", team_owned = false): Machine => ({
  machine_id,
  recipient_account,
  team_owned,
})

class FakeWorker {
  onmessage?: (event: { data: { id: number; reply: string } }) => void
  postMessage({ id, request }: { id: number; request: string }) {
    const body = JSON.parse(request) as { action: string; recipient_metadata?: Machine }
    if (body.action === "host-layer") sealed.push(body.recipient_metadata!.machine_id)
    const data = { operation_id: "op", envelope: "sealed" }
    queueMicrotask(() => this.onmessage?.({ data: { id, reply: JSON.stringify({ data }) } }))
  }
  terminate() {}
}

beforeEach(async () => {
  ;[personal, team, sealed, calls, refuse, role] = [[], [], [], [], false, "admin"]
  ;(globalThis as { Worker: unknown }).Worker = FakeWorker
  ;(globalThis as { addEventListener?: unknown }).addEventListener ??= () => {}
  globalThis.fetch = (async (input: string | URL, init?: RequestInit) => {
    const url = new URL(String(input), "http://console.example.test")
    const path = url.pathname.replace("/api/v1/", "")
    calls.push(`${init?.method ?? "GET"} ${path}`)
    const answer = (data: unknown) => Response.json({ data })
    const place = { workspace_id: "personal", owner_kind: "personal", owner_id: "me", machine_id: "" }
    if (path === "me") return answer(sampleFor("GET /v1/me", { id: "me" }))
    if (path === "environment-vault") return answer(sampleFor("GET /v1/environment-vault"))
    if (path === "environment/scopes") {
      const { scopes } = sampleFor("GET /v1/environment/scopes") as { scopes: object[] }
      return answer({ key_epoch: 1, scopes: [{ ...scopes[0], ...place }] })
    }
    if (path === "environment/grants") {
      const { grants } = sampleFor("GET /v1/environment/grants") as { grants: object[] }
      return answer({ grants: [{ ...grants[0], team_id: "acme", acknowledged: true }] })
    }
    if (path === "environment/teams/acme") {
      const member = { membership_generation: 1, role: "member", active: true, grant_epoch: 1 }
      const members = [
        { ...member, account_id: "me", env_permission: "write" },
        { ...member, account_id: "reader", env_permission: "read" },
        { ...member, account_id: "none", env_permission: "none" },
      ]
      return answer({ ...sampleFor("GET /v1/environment/teams/{team_id}"), team_id: "acme", members })
    }
    if (path === "teams/acme")
      return answer(
        sampleFor("GET /v1/teams/{team_id}", {
          team_id: "acme",
          my_role: role,
          machine_requests: [
            {
              machine_id: "waits",
              alias: "waits",
              requested_by: "me",
              state: "pending",
              requested_at: "2027-01-01T00:00:00Z",
            },
          ],
        } as never),
      )
    if (path === "environment/layers") {
      const items = (url.searchParams.get("owner_kind") === "team" ? team : personal).map((item) => ({
        ...item,
        installation_generation: 1,
        host_key_generation: 1,
        host_public: "key",
        delivery_generation: 0,
        document_id: "",
        fence_generation: 1,
      }))
      return answer({
        items,
        total: items.length,
        pagination: { limit: 50, offset: 0, total: items.length, next_offset: null },
      })
    }
    if (path.startsWith("environment/layers/")) {
      if (refuse) return Response.json({ error: { code: "forbidden", message: "No." } }, { status: 403 })
      const id = path.split("/")[2]
      personal = personal.filter((item) => item.machine_id !== id)
      team = team.filter((item) => item.machine_id !== id)
      return answer(sampleFor("PUT /v1/environment/layers/{machine_id}"))
    }
    if (path.startsWith("environment/scopes/")) {
      const [, , owner_kind, owner_id] = path.split("/")
      const workspace_id = url.searchParams.get("workspace")
      return answer({
        ...place,
        workspace_id,
        owner_kind,
        owner_id,
        key_epoch: 1,
        revision: 1,
        document_id: "anchor",
        envelope: "anchor",
        writer_public: "",
      })
    }
    return new Response(null, { status: 404 })
  }) as typeof fetch
  await vaultCrypto({ action: "unlock" })
  calls = []
})
afterEach(() => {
  lockVault()
  Object.assign(globalThis, real)
})

test("a new machine gets its keys by itself, once", async () => {
  personal = [machine("studio")]
  expect(await deliverMissing()).toEqual({ given: ["studio"], error: undefined })
  expect((await deliverMissing()).given).toEqual([])
  expect(sealed).toEqual(["studio"])
})

test("in a team, a machine that waits for approval or whose person may not read gets nothing", async () => {
  team = [
    machine("waits"),
    machine("theirs", "none"),
    machine("gone", "left"),
    machine("laptop", "reader"),
    machine("server", "left", true),
  ]
  expect((await deliverMissing()).given).toEqual(["laptop", "server"])
  expect(sealed).toEqual(["laptop", "server"])
})

test("a member who can’t see everyone’s requests gives keys to their own and the team’s machines only", async () => {
  role = "member"
  team = [machine("laptop", "reader"), machine("mine"), machine("server", "left", true)]
  expect((await deliverMissing()).given).toEqual(["mine", "server"])
})

test("locked variables ask the server nothing", async () => {
  lockVault()
  personal = [machine("studio")]
  expect((await deliverMissing()).given).toEqual([])
  expect(calls).toEqual([])
})

test("a failure is not tried again until someone asks", async () => {
  personal = [machine("studio")]
  refuse = true
  expect((await deliverMissing()).given).toEqual([])
  await deliverMissing()
  expect(sealed).toEqual(["studio"])
  refuse = false
  await retryDelivery("studio")
  expect(sealed).toEqual(["studio", "studio"])
  expect(personal).toEqual([])
})
