// Browser check that every machine shows its device icon in the list and that the Edit dialog's device type picker saves.
// It runs the console from this checkout against a stub control plane (no real server, nothing is changed) with one machine
// of each device type: the list's icons, the picker's "Automatic (<detected>)" first choice, choosing a type sends
// PATCH {"device_type": id}, choosing Automatic sends {"device_type": ""}.
// usage: [SHOTS=<dir>] node scripts/check-device-type.mjs     PW_MODULE=<playwright-core index.js> PW_CHROMIUM=<chrome path> when not installed
// SHOTS writes console-devices-list.png (the list with all twelve types) and console-devices-picker.png (the picker open).
// Exits 1 when a step fails.
import { createServer } from "node:http"
import { readFileSync, mkdirSync } from "node:fs"
import { spawn } from "node:child_process"
import { createServer as net } from "node:net"

const playwright = await import(process.env.PW_MODULE ?? "playwright-core")
const chromium = playwright.chromium ?? playwright.default.chromium
const freePort = () => new Promise((resolve) => { const s = net().listen(0, "127.0.0.1", () => { const { port } = s.address(); s.close(() => resolve(port)) }) })

// The one list of ids: shared/devicetype/devicetype.go.
const ids = [...readFileSync(new URL("../../shared/devicetype/devicetype.go", import.meta.url), "utf8").matchAll(/^\t[A-Za-z]+\s+= "([a-z-]+)"/gm)].map((m) => m[1])

// A valid object for a schema of the API description: required fields only, the first enum value, empty lists.
const doc = JSON.parse(readFileSync(new URL("../../server/docs/openapi.json", import.meta.url), "utf8"))
const synth = (schema) => {
  if (schema.$ref) return synth(doc.components.schemas[schema.$ref.split("/").pop()])
  if ("const" in schema) return schema.const
  if (schema.enum) return schema.enum[0]
  if (schema.oneOf || schema.anyOf) return synth((schema.oneOf ?? schema.anyOf)[0])
  const own = Object.fromEntries((schema.required ?? []).map((key) => [key, synth(schema.properties?.[key] ?? {})]))
  if (schema.allOf) return Object.assign({}, ...schema.allOf.map(synth), own)
  if (schema.type === "object" || schema.properties) return own
  if (schema.type === "array") return []
  if (schema.type === "integer" || schema.type === "number") return schema.minimum ?? 1
  if (schema.type === "boolean") return false
  return schema.format === "date-time" ? new Date().toISOString() : "x"
}
const make = (name, over) => ({ ...synth({ $ref: `#/components/schemas/${name}` }), ...over })

// One machine per type, each detected as that type; the first one's detected type is what Automatic names.
const machines = ids.map((id, i) => make("Machine", {
  id: `mach_${i}`, alias: `box-${id}`, state: "active", online: true, can_manage: true,
  device_type: id, device_type_detected: id, device_type_override: null,
}))
const patches = []
const answers = (path, method, body) => {
  const found = machines.find((m) => path === `machines/${m.id}`)
  if (found && method === "PATCH") {
    patches.push(JSON.parse(body))
    const type = JSON.parse(body).device_type
    if (type !== undefined) Object.assign(found, { device_type_override: type || null, device_type: type || found.device_type_detected })
    return found
  }
  return found ?? ({
    me: { id: "usr_1", email: "ana@example.test", display_name: "Ana", status: "active", role: "user", workos_subject: "sub_1" },
    workspaces: { items: [{ id: "personal", name: "Personal", kind: "personal", role: "owner" }] },
    announcements: { banner: null, notices: [], unread: 0 },
    machines: { items: machines, total: machines.length },
  })[path]
}
const api = createServer((request, response) => {
  let body = ""
  request.on("data", (chunk) => (body += chunk))
  request.on("end", () => {
    const path = new URL(request.url, "http://x").pathname.replace(/^\/v1\//, "")
    const data = answers(path, request.method, body)
    response.writeHead(data ? 200 : 404, { "content-type": "application/json" })
    response.end(JSON.stringify(data ? { data } : { error: { code: "not_found", message: "stub" } }))
  })
})
await new Promise((resolve) => api.listen(0, "127.0.0.1", resolve))
const apiPort = api.address().port
const port = await freePort()
const next = spawn("bunx", ["next", "dev", "-p", String(port)], {
  env: { ...process.env, PAPERBOAT_SERVER_URL: `http://127.0.0.1:${apiPort}`, WORKOS_REDIRECT_URI: `http://127.0.0.1:${port}/auth/callback`, NEXT_TELEMETRY_DISABLED: "1" },
  stdio: "ignore",
})
let failed = 0
const check = (step, ok, detail = "") => {
  if (!ok) failed++
  console.log(`${ok ? "PASS" : "FAIL"}  ${step}${detail ? `  (${detail})` : ""}`)
}
const shots = process.env.SHOTS
if (shots) mkdirSync(shots, { recursive: true })
let browser
try {
  const origin = `http://127.0.0.1:${port}`
  for (let i = 0; i < 120; i++) { if (await fetch(origin + "/auth/sign-in").then(() => true, () => false)) break; await new Promise((r) => setTimeout(r, 1000)) }
  browser = await chromium.launch(process.env.PW_CHROMIUM ? { executablePath: process.env.PW_CHROMIUM } : {})
  const context = await browser.newContext({ viewport: { width: 1280, height: 1100 } })
  await context.addCookies([{ name: "pb-dev-session", value: "stub", url: origin }])
  const page = await context.newPage()
  await page.goto(origin + "/", { timeout: 120_000 })
  await page.waitForSelector("#machines-table tbody tr", { timeout: 60_000 })
  const shown = await page.$$eval("#machines-table [data-device-type]", (icons) => icons.map((icon) => icon.getAttribute("data-device-type")))
  check("the list shows each machine's own device icon", JSON.stringify(shown) === JSON.stringify(ids), shown.join(","))
  if (shots) await page.screenshot({ path: `${shots}/console-devices-list.png` })

  const edit = async (id) => {
    await page.getByRole("button", { name: `Actions for box-${id}` }).click()
    await page.getByRole("menuitem", { name: "Edit…" }).click()
    return page.getByRole("dialog")
  }
  const choose = async (dialog, name, shot) => {
    await dialog.getByRole("button", { name: "Device type" }).click()
    if (shot && shots) await page.screenshot({ path: `${shots}/${shot}` })
    await page.getByRole("menuitemradio", { name, exact: true }).click()
    await dialog.getByRole("button", { name: "Save" }).click()
    await dialog.waitFor({ state: "detached", timeout: 15_000 })
  }

  let dialog = await edit("laptop")
  const trigger = await dialog.getByRole("button", { name: "Device type" }).innerText()
  check("the picker starts on Automatic with the detected type", trigger.trim() === "Automatic (Laptop)", trigger)
  await choose(dialog, "Mac Studio", "console-devices-picker.png")
  check("choosing a type sends PATCH {device_type: id} and nothing else", JSON.stringify(patches.at(-1)) === JSON.stringify({ device_type: "mac-studio" }), JSON.stringify(patches.at(-1)))
  await page.waitForFunction(() => document.querySelector('#machines-table [data-device-type="mac-studio"]') && !document.querySelector('#machines-table [data-device-type="laptop"]'), null, { timeout: 15_000 }).then(
    () => check("the list shows the new icon", true),
    () => check("the list shows the new icon", false),
  )

  dialog = await edit("laptop")
  const chosen = await dialog.getByRole("button", { name: "Device type" }).innerText()
  check("the picker shows the saved override", chosen.trim() === "Mac Studio", chosen)
  await choose(dialog, "Automatic (Laptop)")
  check("choosing Automatic sends an empty device_type", JSON.stringify(patches.at(-1)) === JSON.stringify({ device_type: "" }), JSON.stringify(patches.at(-1)))
} finally {
  await browser?.close()
  next.kill("SIGTERM")
  api.close()
}
console.log(failed ? `${failed} failed` : "all passed")
process.exit(failed ? 1 : 0)
