import { afterEach, beforeAll, beforeEach, expect, test } from "bun:test"
import { createHash } from "node:crypto"
import { sampleFor } from "@/lib/api-sample"
import { lockVault, vaultCrypto, vaultUnlocked } from "@/lib/envvault/crypto"
import {
  changePassword,
  newRecoveryCode,
  recoverVault,
  recoveryEnabled,
  replaceRecoveryCode,
  setUpVault,
} from "@/lib/envvault/protection"
import { checkPassword, passkeyName, type VaultPasskey } from "@/lib/envvault/passkeys"
import { fixture, loadVaultWasm, WasmWorker } from "@/lib/envvault/testkit"
import { unlockVault, type Vault } from "@/lib/envvault/vault"

// The console's own vault code (crypto.ts worker client, vault.ts, protection.ts) on the real vault WASM, against a
// vault the CLI's code sealed (shared/testdata/contracts/environment-e2ee-v1/cli-vault.json, checked natively by
// TestConsoleFixtureIsANativeVaultWithRecovery in cli/cmd/environmentvault-wasm). Only the browser's Worker and fetch are stood in for.

beforeAll(loadVaultWasm)

const realFetch = globalThis.fetch
const realWorker = (globalThis as { Worker?: unknown }).Worker
let stored: Vault | null
let account: string
let putFails: "never" | "before" | "after"
let sent: string[]
let passkeys: VaultPasskey[]
/** Passkeys another tab adds, one right before each new version of the vault. */
let addedMeanwhile: VaultPasskey[]

/** The control plane's vault endpoints, enough for the console: it names the issuer when no vault exists and chains generations. */
beforeEach(() => {
  ;(globalThis as { Worker: unknown }).Worker = WasmWorker
  ;(globalThis as { addEventListener?: unknown }).addEventListener ??= () => {}
  stored = structuredClone(fixture.vault)
  account = fixture.vault.account_id
  putFails = "never"
  sent = []
  passkeys = []
  addedMeanwhile = []
  globalThis.fetch = (async (input: string | URL, init?: RequestInit) => {
    const url = new URL(String(input), "http://console.example.test")
    sent.push(`${init?.method ?? "GET"} ${url.pathname} ${typeof init?.body === "string" ? init.body : ""}`)
    if (url.pathname === "/api/v1/me") return Response.json({ data: sampleFor("GET /v1/me", { id: account }) })
    if (url.pathname === "/api/v1/environment-vault/passkeys")
      return Response.json({ data: { passkeys, offer_answered: false } })
    if (url.pathname !== "/api/v1/environment-vault") return new Response(null, { status: 404 })
    if (init?.method === "PUT") {
      if (putFails === "before") return Response.json({ error: { code: "unavailable" } }, { status: 500 })
      const added = addedMeanwhile.shift()
      if (added) {
        passkeys = [...passkeys, added]
        return Response.json({ error: { code: "vault_passkeys_changed", message: "Try again." } }, { status: 409 })
      }
      const body = JSON.parse(init.body as string) as { envelope: string; passkeys?: VaultPasskey[] }
      const { envelope } = body
      if (body.passkeys)
        passkeys = passkeys.flatMap((passkey) => {
          const wrapped = body.passkeys!.find(({ id }) => id === passkey.id)
          return wrapped ? [{ ...passkey, ...wrapped }] : []
        })
      const raw = Buffer.from(envelope, "base64url")
      stored = {
        issuer: fixture.vault.issuer,
        account_id: account,
        generation: (stored?.generation ?? 0) + 1,
        document_id: `sha256:${createHash("sha256").update(raw).digest("hex")}`,
        envelope,
      }
      if (putFails === "after") return Response.json({ error: { code: "unavailable" } }, { status: 500 })
      return Response.json({ data: stored })
    }
    return Response.json({ data: { issuer: fixture.vault.issuer, vault: stored ?? null } })
  }) as typeof fetch
})

afterEach(() => {
  lockVault()
  globalThis.fetch = realFetch
  ;(globalThis as { Worker?: unknown }).Worker = realWorker
})

const opens = (secret: string, kind: "password" | "recovery") =>
  unlockVault(secret, kind).then(
    () => {
      lockVault()
      return true
    },
    () => false,
  )

test("a vault the CLI made recovers in the browser: new password and new code, the old ones stop working", async () => {
  await unlockVault(fixture.recovery_code, "recovery")
  expect(vaultUnlocked()).toBe(false) // the code alone does not open the page's vault
  const code = await newRecoveryCode()
  expect(code).toMatch(/^pbvr1-[A-Z2-7]{58}$/)
  await recoverVault("a new password", code)
  expect(vaultUnlocked()).toBe(true)
  expect(stored?.generation).toBe(fixture.vault.generation + 1) // one version, not one per secret
  lockVault()
  expect(await opens(fixture.password, "password")).toBe(false)
  expect(await opens(fixture.recovery_code, "recovery")).toBe(false)
  expect(await opens("a new password", "password")).toBe(true)
  expect(await opens(code, "recovery")).toBe(true)
})

test("neither a password nor a recovery code is ever sent to the server", async () => {
  await unlockVault(fixture.recovery_code, "recovery")
  const code = await newRecoveryCode()
  await recoverVault("secret new password", code)
  await changePassword("another secret password")
  await replaceRecoveryCode(await newRecoveryCode())
  const requests = sent.join("\n")
  for (const secret of [
    fixture.password,
    fixture.recovery_code,
    "secret new password",
    "another secret password",
    code,
  ]) {
    expect(requests).not.toContain(secret)
  }
})

test("a wrong password or recovery code is a refusal, which shows no reference", async () => {
  const wrongPassword = { status: 422, message: "That password isn’t right." }
  await expect(unlockVault("wrong")).rejects.toMatchObject(wrongPassword)
  await expect(checkPassword("wrong")).rejects.toMatchObject(wrongPassword)
  await checkPassword(fixture.password)
  await expect(unlockVault("wrong", "recovery")).rejects.toMatchObject({
    status: 422,
    message: "That recovery code isn’t right.",
  })
})

test("a wrong recovery code opens nothing", async () => {
  expect(await opens("pbvr1-" + "A".repeat(58), "recovery")).toBe(false)
  expect(vaultUnlocked()).toBe(false)
})

test("the unlocked vault changes its password, replaces its recovery code and turns it off", async () => {
  await unlockVault(fixture.password)
  expect(await recoveryEnabled()).toBe(true)
  await changePassword("changed password")
  expect(await opens(fixture.password, "password")).toBe(false)
  expect(await opens("changed password", "password")).toBe(true)

  await unlockVault("changed password")
  const replacement = await newRecoveryCode()
  await replaceRecoveryCode(replacement)
  expect(await opens(fixture.recovery_code, "recovery")).toBe(false)
  expect(await opens(replacement, "recovery")).toBe(true)

  await unlockVault("changed password")
  await replaceRecoveryCode("")
  expect(await recoveryEnabled()).toBe(false)
  expect(await opens(replacement, "recovery")).toBe(false)
  expect(vaultUnlocked()).toBe(true)

  const code = await newRecoveryCode() // and back on
  await replaceRecoveryCode(code)
  expect(await recoveryEnabled()).toBe(true)
  expect(await opens(code, "recovery")).toBe(true)
})

test("without a vault the browser creates one with the issuer the server names, and it recovers", async () => {
  stored = null
  const code = await newRecoveryCode()
  await setUpVault("first password", code)
  expect(vaultUnlocked()).toBe(true)
  expect(stored).toMatchObject({ issuer: fixture.vault.issuer, account_id: account, generation: 1 })
  lockVault()
  expect(await opens("first password", "password")).toBe(true)
  expect(await opens(code, "recovery")).toBe(true)
  expect(await opens("other password", "password")).toBe(false)
})

test("a refused publication drops the browser's keys and changes nothing", async () => {
  await unlockVault(fixture.password)
  putFails = "before"
  await expect(changePassword("never used")).rejects.toBeDefined()
  expect(vaultUnlocked()).toBe(false)
  expect(stored?.envelope).toBe(fixture.vault.envelope)
  expect(await opens(fixture.password, "password")).toBe(true)
})

test("a lost response to a publication that went through still opens the vault", async () => {
  await unlockVault(fixture.password)
  putFails = "after"
  await changePassword("kept password")
  expect(vaultUnlocked()).toBe(true)
  expect(stored?.generation).toBe(fixture.vault.generation + 1)
  lockVault()
  expect(await opens("kept password", "password")).toBe(true)
})

test("a passkey opens the vault, also after a new password and a recovery, and its value reaches no request", async () => {
  const prf = btoa("p".repeat(32))
  const add = { action: "passkey-add", vault: stored, passkey: { id: "cGFzc2tleQ" }, prf }
  await expect(vaultCrypto({ ...add, password: "wrong" })).rejects.toBeDefined()
  const made = await vaultCrypto<VaultPasskey>({ ...add, password: fixture.password })
  passkeys = [{ ...made, name: "Mac", transports: [], created_at: "2026-12-31T00:00:00Z", last_used_at: null }]
  const opensWith = (value: string) =>
    unlockVault({ passkey: passkeys[0], prf: value }).then(
      () => true,
      () => false,
    )
  expect(vaultUnlocked()).toBe(false)
  expect(await opensWith(btoa("q".repeat(32)))).toBe(false)
  expect(await opensWith(prf)).toBe(true)
  expect(vaultUnlocked()).toBe(true)
  await changePassword("changed password")
  lockVault()
  expect(await opensWith(prf)).toBe(true)
  lockVault()
  await unlockVault(fixture.recovery_code, "recovery")
  await recoverVault("recovered password", await newRecoveryCode())
  lockVault()
  expect(await opensWith(prf)).toBe(true)
  expect(sent.join("\n")).not.toContain(prf)
})

const passkeyValue = btoa("p".repeat(32))
/** Passkeys of the stored vault, not saved yet. */
async function makePasskeys(ids: string[]): Promise<VaultPasskey[]> {
  const made: VaultPasskey[] = []
  for (const id of ids) {
    const add = { action: "passkey-add", vault: stored, password: fixture.password, passkey: { id }, prf: passkeyValue }
    const passkey = await vaultCrypto<VaultPasskey>(add)
    made.push({ ...passkey, name: id, transports: [], created_at: "2026-12-31T00:00:00Z", last_used_at: null })
  }
  return made
}
async function everyPasskeyOpens(count: number) {
  expect(passkeys).toHaveLength(count)
  for (const passkey of passkeys) {
    lockVault()
    await unlockVault({ passkey, prf: passkeyValue })
    expect(vaultUnlocked()).toBe(true)
  }
}
const slow = 20_000 // milliseconds: each password is stretched on purpose, and these make several

test(
  "passkeys added in another tab during a new password are kept, and lock nothing",
  async () => {
    // Two in a row: the reason is said, the vault stays open, and the same button works.
    addedMeanwhile = await makePasskeys(["YQ", "Yg"])
    await unlockVault(fixture.password)
    await expect(changePassword("changed password")).rejects.toMatchObject({ code: "vault_passkeys_changed" })
    expect(vaultUnlocked()).toBe(true)
    await changePassword("changed password")
    await everyPasskeyOpens(2)
  },
  slow,
)

test(
  "passkeys added in another tab during a recovery are kept, and Finish goes on working",
  async () => {
    const [first, second, third] = await makePasskeys(["YQ", "Yg", "Yw"])
    await unlockVault(fixture.recovery_code, "recovery")
    const code = await newRecoveryCode()
    addedMeanwhile = [first, second]
    await expect(recoverVault("recovered password", code)).rejects.toMatchObject({ code: "vault_passkeys_changed" })
    addedMeanwhile = [third] // one alone is not even noticed
    await recoverVault("recovered password", code)
    await everyPasskeyOpens(3)
    lockVault()
    expect(await opens(code, "recovery")).toBe(true)
  },
  slow,
)

test("a passkey is named after the system or the key it is on, and never twice the same", () => {
  const mac = "Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/537.36 Chrome/147.0"
  expect(passkeyName([], "platform", ["internal"], mac)).toBe("Mac")
  expect(passkeyName(["Mac", "Mac 2"], "platform", ["internal"], mac)).toBe("Mac 3")
  expect(passkeyName([], "cross-platform", ["usb", "nfc"], mac)).toBe("Security key")
  expect(passkeyName([], "cross-platform", ["hybrid", "internal"], mac)).toBe("Phone")
  expect(passkeyName([], null, [], "Mozilla/5.0 (iPhone; CPU iPhone OS 18_4 like Mac OS X)")).toBe("iPhone")
})
