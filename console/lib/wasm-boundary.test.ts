import { beforeAll, expect, test } from "bun:test"
import { readFileSync } from "node:fs"
import { createRequire } from "node:module"
import { join } from "node:path"
import { recordingVaultRequest, toBase64 } from "@/lib/recordings"
import { channelModes, connectConfig, verifyTicketKey } from "@/lib/terminal/browser-root-key"
import { BROWSER_E2EE_SUBPROTOCOL, TICKET_PREFIX } from "@/lib/terminal/browser-ticket"
import { recordingArgs, type BrowserTerminalAPI } from "@/lib/terminal/browser-terminal-wasm"

// The console talks to two Go WASM modules (cli/cmd/browserterminal-wasm, cli/cmd/environmentvault-wasm) through
// untyped calls. These load the modules `bun run check` builds and call them exactly as the console does, so a
// change of arguments or encoding on either side fails here instead of in a browser.

type Reply = { error?: string; message?: string; result?: unknown }
const terminal = () =>
  (globalThis as unknown as { paperboatBrowserTerminal: Record<string, (...args: unknown[]) => unknown> })
    .paperboatBrowserTerminal
const vault = (json: string) =>
  (globalThis as unknown as { paperboatEnvironmentVault: (json: string) => Promise<string> }).paperboatEnvironmentVault(
    json,
  )

async function start(dir: string, wasm: string, ready: () => unknown) {
  const assets = join(import.meta.dir, "..", "public", dir)
  createRequire(import.meta.url)(join(assets, "wasm_exec.js"))
  const go = new (
    globalThis as unknown as {
      Go: new () => { importObject: WebAssembly.Imports; run(i: WebAssembly.Instance): Promise<void> }
    }
  ).Go()
  const { instance } = await WebAssembly.instantiate(readFileSync(join(assets, wasm)), go.importObject)
  void go.run(instance)
  for (let i = 0; i < 500 && !ready(); i++) await new Promise((r) => setTimeout(r, 10))
  if (!ready()) throw new Error(`${wasm} did not start; run bun run terminal:wasm and bun run vault:wasm`)
}

beforeAll(async () => {
  // Each module ships its own wasm_exec.js (the vault may be TinyGo's); load one after the other.
  await start(
    "terminal",
    "browserterminal.wasm",
    () => (globalThis as { paperboatBrowserTerminal?: unknown }).paperboatBrowserTerminal,
  )
  await start(
    "environment-vault",
    "environment-vault.wasm",
    () => (globalThis as { paperboatEnvironmentVault?: unknown }).paperboatEnvironmentVault,
  )
})

const recordingID = "rec_00000000-0000-4000-8000-000000000000"

test("the terminal module takes recordingRead and recordingControl with the console's arguments", async () => {
  // A valid call reaches the connection lookup (none here); wrong arguments are refused before it.
  const read = (await terminal().recordingRead(...recordingArgs.read("connection_missing", recordingID))) as Reply
  expect(read.error).toBe("connection_closed")
  const control = (await terminal().recordingControl(
    ...recordingArgs.control("connection_missing", "record-start"),
  )) as Reply
  expect(control.error).toBe("connection_closed")
})

test("the terminal module takes machineRequest and machineRead with the console's arguments", async () => {
  const request = (await terminal().machineRequest("connection_missing", {
    action: "inbox-delete",
    file_id: "0123456789abcdef",
  })) as Reply
  expect(request.error).toBe("connection_closed")
  const read = (await terminal().machineRead("connection_missing", {
    action: "inbox-read",
    file_id: "0123456789abcdef",
    offset: 1 << 20,
    length: 1 << 20,
    etag: '"e"',
  })) as Reply
  expect(read.error).toBe("connection_closed")
})

test("the terminal module starts a connection of every kind the console opens", async () => {
  const api = terminal() as unknown as BrowserTerminalAPI
  const random = () => Buffer.from(crypto.getRandomValues(new Uint8Array(32))).toString("base64url")
  const key = random()
  const root = await api.inspectRoot(key)
  if ("error" in root) throw new Error(root.message)
  const pin = await verifyTicketKey(api, "acct_1", key, root.fingerprint, root.root_key_id)
  const shell = { terminal_session_id: "term_1", role: "owner", from_sequence: "0", at_live_boundary: true }
  const connect = async (use: Parameters<typeof connectConfig>[4]) => {
    const identity = await api.createIdentity()
    if ("error" in identity) throw new Error(identity.message)
    // Nothing answers at this address: a config the module accepts gets an id, and the connection is left at once.
    const url = "wss://127.0.0.1:1/v1/browser-terminal"
    const started = await api.connect(
      identity.id,
      connectConfig(url, [BROWSER_E2EE_SUBPROTOCOL, TICKET_PREFIX + random()], "machine_1", pin, use),
      () => undefined,
    )
    if (started.id) api.leave(started.id)
    return started
  }
  for (const use of [shell, ...channelModes.map((mode) => ({ mode }))])
    expect(await connect(use)).toEqual({ id: expect.stringMatching(/^connection_/) })
  expect(await connect({ mode: "other" as never })).toMatchObject({ error: "invalid_request" })
})

// One token with its keys: shared/recipe/recipe_test.go derives the same keys from its secret.
const recipeToken = JSON.parse(
  readFileSync(join(import.meta.dir, "../../shared/recipe/testdata/token.json"), "utf8"),
) as Record<"id" | "token" | "auth" | "public_key", string>

test("the vault module makes a recipe token with the vault locked, and a rotate keeps its id", async () => {
  const make = async (token_id?: string) =>
    (JSON.parse(await vault(JSON.stringify({ action: "recipe-token", token_id }))) as { data: typeof recipeToken }).data
  const first = await make()
  expect(Object.keys(first).sort()).toEqual(Object.keys(recipeToken).sort())
  expect(first.token).toMatch(/^pbr_[a-z2-7]{10}_[a-z2-7]{52}$/)
  expect(first.token.length).toBe(recipeToken.token.length)
  expect(atob(first.auth).length).toBe(atob(recipeToken.auth).length)
  expect(atob(first.public_key).length).toBe(atob(recipeToken.public_key).length)
  const next = await make(first.id)
  expect(next.id).toBe(first.id)
  expect(next.token).not.toBe(first.token)
})

test("the vault module makes a recording key from the console's request and answers in base64url", async () => {
  const request = recordingVaultRequest({
    action: "recording-key-create",
    team_id: "team-check",
    viewers: [{ account_id: "user_check", sharing_public_key: recipeToken.public_key }],
  })
  const reply = JSON.parse(await vault(JSON.stringify(request))) as {
    data?: { key: { generation: number; public_key: string }; grants: { account_id: string; sealed: string }[] }
    error?: string
  }
  expect(reply.error).toBeUndefined()
  expect(reply.data?.key.generation).toBe(1)
  expect(reply.data?.grants.map((grant) => grant.account_id)).toEqual(["user_check"])
  expect(reply.data?.key.public_key).toMatch(/^[A-Za-z0-9_-]{1622}$/)
})

test("the vault module takes a segment file as base64url inside the one JSON request", async () => {
  // An unknown handle is refused by the engine itself; a request it can't read answers "Invalid ENV operation."
  const request = recordingVaultRequest({
    action: "recording-segment",
    handle: "handle_missing",
    file: toBase64(new Uint8Array(4096).fill(250)),
  })
  expect(request.file).toMatch(/^[A-Za-z0-9_-]+$/)
  const reply = JSON.parse((await vault(JSON.stringify(request))) ?? "null") as { error?: string } | null
  expect(reply?.error).toBeDefined()
  expect(reply?.error).not.toBe("Invalid ENV operation.")
})
