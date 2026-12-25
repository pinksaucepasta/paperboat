import { beforeAll, expect, test } from "bun:test"
import { readFileSync } from "node:fs"
import { createRequire } from "node:module"
import { mkdtempSync } from "node:fs"
import { tmpdir } from "node:os"
import { join } from "node:path"
import { droppedFiles, filesFor, isFolder, pickedFolder } from "@/lib/folder-upload"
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

const packer = async () =>
  ({
    packFolder: (request: object) => terminal().packFolder(JSON.stringify(request)),
  }) as unknown as BrowserTerminalAPI

/** What tar finds in a packed folder: every path, and the text of its files. */
async function unpacked(folder: File) {
  const dir = mkdtempSync(join(tmpdir(), "folder-"))
  await Bun.write(join(dir, "folder.tar"), folder)
  const list = Bun.spawnSync(["tar", "-tf", join(dir, "folder.tar")], { env: { ...process.env, LC_ALL: "C.UTF-8" } })
  expect(list.exitCode).toBe(0)
  Bun.spawnSync(["tar", "-xf", join(dir, "folder.tar"), "-C", dir])
  const paths = list.stdout.toString().trimEnd().split("\n")
  const text = (path: string) => Bun.file(join(dir, path)).text()
  return { paths, text }
}

/** A dropped folder as browsers hand it over: at most 100 entries a time. A string is a file's text. */
type Tree = { [name: string]: string | Tree }
function dirEntry(name: string, tree: Tree): FileSystemEntry {
  const left = Object.entries(tree).map(([child, content]) =>
    typeof content === "string"
      ? { name: child, fullPath: `/${child}`, file: (take: (file: File) => void) => take(new File([content], child)) }
      : dirEntry(child, content),
  )
  const createReader = () => ({ readEntries: (take: (entries: unknown[]) => void) => take(left.splice(0, 100)) })
  return { name, fullPath: `/${name}`, isDirectory: true, createReader } as unknown as FileSystemEntry
}
const dropOf = (...items: (File | FileSystemEntry)[]) =>
  ({
    files: [],
    items: items.map((item) => ({
      kind: "file",
      getAsFile: () => (item instanceof File ? item : new File([], item.name)),
      webkitGetAsEntry: () => (item instanceof File ? { isDirectory: false } : item),
    })),
  }) as unknown as DataTransfer

test("dropped folders and files arrive in order, each folder whole: many entries, empty and hidden ones", async () => {
  const many = Object.fromEntries(Array.from({ length: 250 }, (_, at) => [`${at}.txt`, `text ${at}`]))
  const photos = { ".hidden": "h", empty: {}, many, deep: { er: { "ünï.txt": "u" } } }
  const drop = dropOf(dirEntry("photos", photos), new File(["n"], "note.txt"), dirEntry("nothing", {}))
  const files = await droppedFiles(drop, packer)
  expect(files.map((file) => [file.name, isFolder(file)])).toEqual([
    ["photos", true],
    ["note.txt", false],
    ["nothing", true],
  ])
  const { paths, text } = await unpacked(files[0])
  expect(paths.length).toBe(256)
  expect(paths.slice(0, 5)).toEqual([".hidden", "deep/", "deep/er/", "deep/er/ünï.txt", "empty/"])
  expect(await text("many/249.txt")).toBe("text 249")
  expect((await unpacked(files[2])).paths).toEqual([""])
})

test("a chosen folder is packed with its folders; a browser that gives plain files instead keeps them", async () => {
  const file = (path: string, text: string) =>
    Object.defineProperty(new File([text], path.split("/").pop()!), "webkitRelativePath", { value: path }) as File
  const [folder] = await pickedFolder([file("docs/b/two.txt", "2"), file("docs/one.txt", "1")], packer)
  expect(folder.name).toBe("docs")
  expect((await unpacked(folder)).paths).toEqual(["b/", "b/two.txt", "one.txt"])
  const plain = [new File(["x"], "x.txt")]
  expect(await pickedFolder(plain, packer)).toEqual(plain)
})

test("a folder gets the names its machine can store, or is refused before anything is sent", async () => {
  const [folder] = await droppedFiles(dropOf(dirEntry("docs", { "a:b.txt": "x" })), packer)
  expect(await filesFor("linux", [folder], packer)).toEqual([folder])
  const [renamed] = await filesFor("windows", [folder], packer)
  expect(isFolder(renamed)).toBe(true)
  expect((await unpacked(renamed as File)).paths).toEqual(["a_b.txt"])
  const [twice] = await droppedFiles(dropOf(dirEntry("docs", { "A.txt": "x", "a.txt": "y" })), packer)
  await expect(filesFor("darwin", [twice], packer)).rejects.toThrow(/Nothing was sent.*same name/)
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
