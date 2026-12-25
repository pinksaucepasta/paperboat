// Folders in the browser, against scripts/pages-stub.mjs (its header says how to start the stub and the console) and the real
// packer of the terminal's WASM: a folder and a file dropped on a terminal, a folder chosen in its Upload dialog, both
// dropped on the Files page, and a folder dropped to send to a phone. What the page uploads is unpacked and compared with
// the folder on disk.
//   ORIGIN=http://127.0.0.1:3171 PW_CHROMIUM=<chromium> [PW_MODULE=<playwright-core index.mjs>] [SHOTS=<folder>] node scripts/check-folder-drop.mjs
import { execFileSync } from "node:child_process"
import { mkdirSync, mkdtempSync, writeFileSync } from "node:fs"
import { tmpdir } from "node:os"
import { join } from "node:path"
import { machineTicket } from "./machine-stub.mjs"
const { chromium } = await import(process.env.PW_MODULE ?? "playwright-core")
const origin = process.env.ORIGIN ?? "http://127.0.0.1:3171"
const shots = process.env.SHOTS
let failed = 0

// The folder a person has: nested, empty and hidden entries, and more files than a browser lists at once.
const root = mkdtempSync(join(tmpdir(), "folder-drop-"))
const folder = join(root, "photos")
const note = join(root, "note.txt")
for (const dir of ["many", "empty", "deep/er"]) mkdirSync(join(folder, dir), { recursive: true })
for (let at = 0; at < 130; at++) writeFileSync(join(folder, "many", `${at}.txt`), `text ${at}`)
writeFileSync(join(folder, ".hidden"), "h")
writeFileSync(join(folder, "deep/er/ünï.txt"), "u".repeat(700))
writeFileSync(note, "note")

// The machine's side, in place of the encryption worker: it takes every upload. Folders are packed by the real Go code.
function worker() {
  const told = new BroadcastChannel("uploads")
  const transfers = new Map()
  let last = 0
  const go = (async () => {
    await import("/terminal/wasm_exec.js")
    const runtime = new globalThis.Go()
    const wasm = await (await fetch("/terminal/browserterminal.wasm")).arrayBuffer()
    void runtime.run((await WebAssembly.instantiate(wasm, runtime.importObject)).instance)
    while (!globalThis.paperboatBrowserTerminal) await new Promise((resolve) => setTimeout(resolve, 10))
    return globalThis.paperboatBrowserTerminal
  })()
  const methods = {
    ready: () => null,
    createIdentity: () => ({ id: `identity_${++last}`, public_key_sha256: "0".repeat(64) }),
    inspectRoot: () => ({ root_key_id: "key_stub", fingerprint: "0".repeat(64) }),
    connect: ([, config], callbackID) => {
      const connection_id = `connection_${++last}`
      const screen = new TextEncoder().encode("ready\r\n$ ")
      // The machine's own channel (the Files page's Inbox list) has no terminal to attach to.
      const event =
        config.mode === "machine"
          ? { type: "state", state: "connected" }
          : { type: "attached", role: "owner", columns: 80, rows: 24, screen, screen_sequence: "0" }
      const send = () =>
        self.postMessage({ type: "events", callbackID, batch: { id: 1, events: [{ connection_id, ...event }] } })
      setTimeout(send, 20)
      return { id: connection_id }
    },
    machineRequest: ([, { action }]) =>
      action === "inbox-list"
        ? { result: { items: [], total: 0 } }
        : { error: "invalid_request", message: "The stub does not answer this." },
    sendInput: ([, data]) => told.postMessage({ typed: new TextDecoder().decode(data) }),
    packFolder: async ([request]) => (await go).packFolder(request),
    hashFile: async ([file]) => (await go).hashFile(file),
    fileRequest: ([, { action, files, transfer_id, app_id }]) => {
      if (action === "policy") return { result: { policy: { max_batch_files: 10, automatic_max_batch_bytes: 2e9 } } }
      if (action === "create") {
        const made = files.map(({ directory, ...file }) => {
          const transfer = { ...file, transfer_id: `transfer_${++last}`, committed_offset: 0, state: "created" }
          transfers.set(transfer.transfer_id, { transfer, directory, app: app_id })
          return transfer
        })
        return { result: { transfers: made } }
      }
      const { transfer, app } = transfers.get(transfer_id)
      // What a machine keeps for a phone is never published in its Inbox.
      const settled = app
        ? { state: "pending" }
        : { state: "published", receipt_path: `/home/ana/Inbox/${transfer.basename}` }
      return { result: { transfer: { ...transfer, ...settled } } }
    },
    uploadFile: async ([, { transfer_id }, file]) => {
      const { transfer, directory = false, app } = transfers.get(transfer_id)
      told.postMessage({ name: transfer.basename, directory, app, bytes: new Uint8Array(await file.arrayBuffer()) })
      return { result: { offset: file.size, done: true } }
    },
  }
  self.onmessage = async ({ data }) => {
    if (data.type !== "call") return
    const value = await methods[data.method]?.(data.args, data.callbackID)
    self.postMessage({ type: "result", id: data.id, value: value ?? {} })
  }
}

const browser = await chromium.launch({ executablePath: process.env.PW_CHROMIUM })
const context = await browser.newContext({ viewport: { width: 1280, height: 900 } })
context.setDefaultTimeout(20_000)
await context.addCookies(
  Object.entries({ "pb-dev-session": "rows", "pb-workspace": "personal" }).map(([name, value]) => ({
    name,
    value,
    url: origin,
  })),
)
await context.addInitScript(() => {
  window.uploads = []
  window.typed = ""
  new BroadcastChannel("uploads").onmessage = ({ data }) => {
    if (data.typed) window.typed += data.typed
    else
      window.uploads.push({
        ...data,
        bytes: undefined,
        base64: data.bytes.toBase64?.() ?? btoa(Array.from(data.bytes, (byte) => String.fromCharCode(byte)).join("")),
      })
  }
})
await context.route("**/terminal/browser-terminal-worker.js*", (route) =>
  route.fulfill({ contentType: "text/javascript", body: `(${worker})()` }),
)
await context.route("**/api/v1/terminal-sessions/*/browser-ticket", async (route) => {
  const sharing = route.request().url().replace("/browser-ticket", "/sharing")
  const session = await context.request.get(sharing).then((answer) => answer.json())
  await route.fulfill({ json: { data: { ...machineTicket(session.data.target.machine_id), role: "owner" } } })
})

await context.route(/\/api\/v1\/apps\/[^/]+\/deliveries/, (route) =>
  route.fulfill({ json: { data: { delivery_id: "delivery_1", machine_id: "m1" } } }),
)

const expect = (ok, detail) => {
  if (!ok) throw new Error(typeof detail === "string" ? detail : JSON.stringify(detail))
}
const shot = async (page, name) => {
  if (!shots) return
  // A chevron or a box may still be turning; a skeleton's pulse never ends, so only transitions are waited for.
  await page.evaluate(() =>
    Promise.all(
      document
        .getAnimations()
        .filter((one) => one instanceof CSSTransition)
        .map((one) => one.finished.catch(() => undefined)),
    ),
  )
  await page.screenshot({ caret: "initial", path: `${shots}/folder-${name}.png` })
}
async function step(what, path, test) {
  const page = await context.newPage()
  try {
    await page.goto(`${origin}${path}`)
    await test(page)
    console.log(`PASS  ${what}`)
  } catch (error) {
    failed++
    console.log(`FAIL  ${what}  (${error.message.split("\n")[0]})`)
    console.log(
      await page
        .locator("body")
        .innerText()
        .then(
          (text) => text.slice(0, 1500),
          () => "",
        ),
    )
  } finally {
    await page.close()
  }
}
/** Drops files and folders of this disk on the middle of `target`, as a person does. */
async function drop(page, target, files) {
  const box = await target.boundingBox()
  const at = { x: box.x + box.width / 2, y: box.y + box.height / 2 }
  const client = await context.newCDPSession(page)
  for (const type of ["dragEnter", "dragOver", "drop"])
    await client.send("Input.dispatchDragEvent", { type, ...at, data: { items: [], files, dragOperationsMask: 1 } })
}
/** The uploads of the page once there are `count`; the folder's is unpacked and must be the folder on disk. */
async function arrived(page, count) {
  await page.waitForFunction((count) => window.uploads.length >= count, count)
  const uploads = await page.evaluate(() => window.uploads)
  expect(
    uploads.length === count,
    uploads.map(({ name }) => name),
  )
  const packed = uploads.find(({ name }) => name === "photos")
  expect(packed?.directory === true, "the folder did not go up as a folder")
  const out = mkdtempSync(join(tmpdir(), "folder-arrived-"))
  execFileSync("tar", ["-xf", "-", "-C", out], { input: Buffer.from(packed.base64, "base64") })
  execFileSync("diff", ["-r", folder, out]) // fails when anything differs
  const other = uploads.find(({ name }) => name === "note.txt")
  if (count > 1) expect(other?.directory === false && atob(other.base64) === "note", "the file beside the folder")
}
const attached = (page) =>
  page.waitForFunction(() => document.querySelector(".terminal-host")?.paperboatTerminalText?.().includes("ready"))

await step(
  "a folder and a file dropped on a terminal arrive, and their paths are typed",
  "/terminals/term_1",
  async (page) => {
    await attached(page)
    await drop(page, page.locator(".terminal-host").first(), [folder, note])
    await arrived(page, 2)
    await page.waitForFunction(() => window.typed.includes("/home/ana/Inbox/photos /home/ana/Inbox/note.txt"))
  },
)
await step("a chosen folder waits for more in the Upload dialog, then goes up", "/terminals/term_1", async (page) => {
  await attached(page)
  await page.getByRole("button", { name: "Upload files", exact: true }).first().click()
  const dialog = page.getByRole("dialog")
  // A folder field names no empty folder: compare with a folder that has none.
  execFileSync("rm", ["-r", join(folder, "empty")])
  await dialog.getByLabel("Folder", { exact: true }).setInputFiles(folder)
  await dialog.getByRole("button", { name: "Add a folder" }).waitFor()
  await shot(page, "chosen")
  expect((await page.evaluate(() => window.uploads.length)) === 0, "it went up before the person said so")
  await dialog.getByRole("button", { name: "Upload 1 folder" }).click()
  await arrived(page, 1)
  mkdirSync(join(folder, "empty"))
})
await step(
  "a folder and a file dropped on the Files page are sent to the machine",
  "/files?machine=m1",
  async (page) => {
    // The buttons are in the server's HTML, before the page takes drops. What the machine says of its Inbox is shown
    // only once the page runs.
    await page.getByText("homelab’s Inbox is empty").waitFor()
    await drop(page, page.locator("body"), [folder, note])
    await arrived(page, 2)
    await page.getByRole("status").filter({ hasText: "Sent 2 of 2 to homelab" }).waitFor()
    await shot(page, "sent")
  },
)
await step("a folder dropped to send to a phone goes up as a folder", "/machines/m5", async (page) => {
  await page.getByRole("button", { name: "Send files", exact: true }).click()
  const zone = page.getByRole("dialog").locator("[data-file-drop]:enabled")
  await zone.waitFor()
  await drop(page, zone, [folder])
  await arrived(page, 1)
  expect((await page.evaluate(() => window.uploads[0].app)) === "m5", "it was not held for the phone")
  await page.getByRole("status").filter({ hasText: "Sent 1 of 1 to Pixel 9" }).waitFor()
  await shot(page, "to-phone")
})
await browser.close()
process.exit(failed ? 1 : 0)
