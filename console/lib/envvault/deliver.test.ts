import { afterEach, beforeEach, expect, jest, test } from "bun:test"
import { sampleFor } from "@/lib/api-sample"
import { lockVault, vaultCrypto } from "@/lib/envvault/crypto"
import { deliverMissing, deliverSoon, deliveryError, sendTo, subscribeDelivery } from "@/lib/envvault/deliver"
import { placesMissingOn, type EnvScope } from "@/lib/envvault/vault"

// The engine is a worker and the server a fetch; stand-ins that say who lacks a key and record who is given one.
const real = { fetch: globalThis.fetch, Worker: (globalThis as { Worker?: unknown }).Worker }
type Machine = { machine_id: string; recipient_account: string; team_owned: boolean }
let personal: Machine[]
let team: Machine[]
let sealed: string[]
let calls: string[]
let refuse: boolean
let broken: { status: number; code: string } | undefined // the personal place's list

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
  ;[personal, team, sealed, calls, refuse, broken] = [[], [], [], [], false, undefined]
  ;(globalThis as { Worker: unknown }).Worker = FakeWorker
  ;(globalThis as { addEventListener?: unknown }).addEventListener ??= () => {}
  globalThis.fetch = (async (input: string | URL, init?: RequestInit) => {
    const url = new URL(String(input), "http://console.example.test")
    const path = url.pathname.replace("/api/v1/", "")
    calls.push(`${init?.method ?? "GET"} ${path}`)
    const answer = (data: unknown) => Response.json({ data })
    const place = { workspace_id: "personal", owner_kind: "personal", owner_id: "me", machine_id: "" }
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
    if (path === "environment/layers") {
      if (broken && url.searchParams.get("owner_kind") === "personal")
        return Response.json({ error: { code: broken.code, message: "No." } }, { status: broken.status })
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

const mine: EnvScope = { kind: "personal", owner: "me", machine: "", workspace: "personal" }

test("a new machine gets its keys by itself, once", async () => {
  personal = [machine("studio")]
  expect(await deliverMissing()).toEqual(["studio"])
  expect(await deliverMissing()).toEqual([])
  expect(sealed).toEqual(["studio"])
})

test("locked variables ask the server nothing", async () => {
  lockVault()
  personal = [machine("studio")]
  expect(await deliverMissing()).toEqual([])
  expect(calls).toEqual([])
})

test("a failure is not tried again until someone asks", async () => {
  personal = [machine("studio")]
  refuse = true
  await deliverMissing()
  await deliverMissing()
  expect(sealed).toEqual(["studio"])
  expect(await placesMissingOn("studio", [mine])).toEqual([mine])
  await expect(sendTo("studio", [mine])).rejects.toThrow("No.")
  refuse = false
  await sendTo("studio", [mine])
  expect(await placesMissingOn("studio", [mine])).toEqual([])
})

test("a place that fails, as when a company sign-in is due, does not stop the others and says why", async () => {
  for (const status of [403, 404, 503]) {
    team = [machine("server", "left", true)]
    broken = { status, code: "x" }
    expect(await deliverMissing()).toEqual(["server"])
    lockVault()
    await vaultCrypto({ action: "unlock" })
  }
  team = []
  let seen: Error | undefined
  const stop = subscribeDelivery((outcome) => (seen = deliveryError(outcome, "studio", [mine])))
  await deliverMissing()
  stop()
  expect(seen?.message).toBe("No.")
})

test("many changes make one round now and one after a minute, and the last is not lost", async () => {
  jest.useFakeTimers()
  try {
    const rounds = () => calls.filter((call) => call === "GET environment/scopes").length
    const pass = async (ms: number) => {
      for (let t = 0; t < ms; t += 1000) {
        jest.advanceTimersByTime(1000)
        for (let i = 0; i < 100; i++) await Promise.resolve()
      }
    }
    const change = () => void deliverSoon(async () => {})
    change()
    await pass(2000)
    expect(rounds()).toBe(1)
    for (let i = 0; i < 10; i++) {
      change()
      await pass(3000)
    }
    expect(rounds()).toBe(1)
    await pass(40_000)
    expect(rounds()).toBe(2)
    await pass(300_000)
    expect(rounds()).toBe(2)
  } finally {
    jest.useRealTimers()
  }
})
