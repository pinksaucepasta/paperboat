import { afterAll, beforeAll, beforeEach, expect, test } from "bun:test"
import { fixture, loadVaultWasm, WasmWorker } from "@/lib/envvault/testkit"
import type { Vault } from "@/lib/envvault/vault"
import { sampleFor } from "@/lib/api-sample"

// The vault over page loads: each `page()` is this module anew, as a load of the console is, over one browser's storage.

const browser = globalThis as unknown as { localStorage?: unknown; Worker?: unknown; fetch: typeof fetch }
const real = { localStorage: browser.localStorage, Worker: browser.Worker, fetch: browser.fetch, now: Date.now }
let storage: Map<string, string>
let vault: Vault | null
let clock: number

beforeAll(loadVaultWasm)
beforeEach(() => {
  storage = new Map()
  vault = structuredClone(fixture.vault)
  clock = real.now()
  Date.now = () => clock
  browser.localStorage = {
    getItem: (key: string) => storage.get(key) ?? null,
    setItem: (key: string, value: string) => void storage.set(key, value),
    removeItem: (key: string) => void storage.delete(key),
  }
  browser.Worker = WasmWorker
  browser.fetch = (async (input: string | URL) =>
    Response.json({
      data: String(input).includes("environment-vault")
        ? { issuer: fixture.vault.issuer, vault }
        : sampleFor("GET /v1/me", { id: fixture.vault.account_id }),
    })) as typeof fetch
})
afterAll(() => {
  Date.now = real.now
  Object.assign(browser, { localStorage: real.localStorage, Worker: real.Worker, fetch: real.fetch })
})

let loads = 0
const page = async () => {
  // The last page's worker went with it; what it kept stays.
  new WasmWorker("").terminate()
  return (await import(`./crypto.ts?load=${++loads}`)) as typeof import("@/lib/envvault/crypto")
}
const names = (crypto: Awaited<ReturnType<typeof page>>) =>
  crypto.vaultCrypto<{ names: unknown[] }>({ action: "record-names", vault, records: [] })
const unlock = (crypto: Awaited<ReturnType<typeof page>>) =>
  crypto.vaultCrypto({ action: "unlock", vault, password: fixture.password })

test("an unlocked vault is still unlocked after a page load, until it is locked", async () => {
  await unlock(await page())
  const next = await page()
  expect(next.vaultUnlocked()).toBe(true)
  await names(next)
  next.lockVault()
  expect(next.vaultUnlocked()).toBe(false)
  const last = await page()
  expect(last.vaultUnlocked()).toBe(false)
  await expect(names(last)).rejects.toThrow()
})

test("a vault started over elsewhere is locked here, and nothing stays kept", async () => {
  await unlock(await page())
  vault = null
  const next = await page()
  await expect(next.vaultCrypto({ action: "status", vault: fixture.vault })).rejects.toThrow("locked")
  expect(next.vaultUnlocked()).toBe(false)
  expect(storage.has("pb-vault")).toBe(false)
})

test("with a time set it locks after that long without use, also over a page load", async () => {
  const first = await page()
  await unlock(first)
  clock += 30 * 24 * 60 * 60_000
  expect(first.vaultUnlocked()).toBe(true) // never, unless asked for
  first.setVaultLockAfter(15)
  clock += 14 * 60_000
  expect(first.vaultUnlocked()).toBe(true)
  clock += 2 * 60_000
  expect(first.vaultUnlocked()).toBe(false)
  const next = await page()
  expect(next.vaultUnlocked()).toBe(false)
  await expect(names(next)).rejects.toThrow()
  expect(storage.has("pb-vault")).toBe(false)
})
