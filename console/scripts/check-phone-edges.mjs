// Browser check of two console details against a stub control plane (no real server, nothing is changed):
// 1. a phone is a row of the machines list like any other: the phone icon, "Connected" or its last-seen time,
//    its platform, and no "Paperboat app" placeholder;
// 2. a machine's Network section shows only the two edges it uses, fastest first and neither called primary or backup (it stays connected to both);
// 2b. Send files: the app machine's row, its page, the Files page and an Inbox file's "Send to" share one dialog with every machine
//    and app machine in one list, narrowed by its tags and a search, with "Add all" for what is left; a closed app machine can be chosen and says what will happen; an offline machine is listed, not choosable;
// 3. the machine page header is the name with a status dot (no meta line, tags once), and Details has Front desk, no Workspace,
//    and an Address that is plain text with a copy button when there is one address; Share and New terminal stay on one line;
// 3b. an app machine, and a machine open only by a rule, never show a computer's buttons and tabs, also while they load;
// 4. a page below a single item (a tunnel's Requests) keeps its whole path clear of the bell.
// usage: [SHOTS=<dir>] node scripts/check-phone-edges.mjs     PW_MODULE=<playwright-core index.js> PW_CHROMIUM=<chrome path> when not installed
// SHOTS writes machines-list-, machine-top- and machine-network-{desktop,phone}-{dark,light}.png. Exits 1 when a step fails.
import { createServer } from "node:http"
import { readFileSync, mkdirSync } from "node:fs"
import { spawn } from "node:child_process"
import { createServer as net } from "node:net"
import { machineTicket, stubMachines } from "./machine-stub.mjs"

const playwright = await import(process.env.PW_MODULE ?? "playwright-core")
const chromium = playwright.chromium ?? playwright.default.chromium
const freePort = () =>
  new Promise((resolve) => {
    const s = net().listen(0, "127.0.0.1", () => {
      const { port } = s.address()
      s.close(() => resolve(port))
    })
  })

// A valid object for a schema of the API description: required fields only, the first enum value, empty lists.
const doc = JSON.parse(readFileSync(new URL("../../server/docs/openapi.json", import.meta.url), "utf8"))
const synth = (schema) => {
  if (schema.$ref) return synth(doc.components.schemas[schema.$ref.split("/").pop()])
  if ("const" in schema) return schema.const
  if (schema.enum) return schema.enum[0]
  if (schema.oneOf || schema.anyOf) return synth((schema.oneOf ?? schema.anyOf)[0])
  const own = Object.fromEntries((schema.required ?? []).map((key) => [key, synth(schema.properties?.[key] ?? {})]))
  if (schema.allOf) return Object.assign({}, ...schema.allOf.map(synth), own)
  const type = Array.isArray(schema.type) ? schema.type.find((t) => t !== "null") : schema.type
  if (type === "object" || schema.properties) return own
  if (type === "array") return []
  if (type === "integer" || type === "number") return schema.minimum ?? 1
  if (type === "boolean") return false
  return schema.format === "date-time" ? new Date().toISOString() : "x"
}
const make = (name, over) => ({ ...synth({ $ref: `#/components/schemas/${name}` }), ...over })

const hosting = {
  ...synth({ $ref: "#/components/schemas/MachineCapabilities" }),
  ...Object.fromEntries(["terminal_host", "file_receive"].map((name) => [name, { configured: true, observed: true }])),
}
const machines = [
  make("Machine", {
    id: "mach_0",
    alias: "apple",
    owner_account: "usr_1",
    state: "online",
    online: true,
    can_manage: true,
    can_maintain: true,
    device_type: "laptop",
    device_type_detected: "laptop",
    device_type_override: null,
    platform: "darwin",
    architecture: "arm64",
    assigned_ip: "127.100.1.33",
    permissions: ["terminal"],
    capabilities: hosting,
    tags: ["tag:prod"],
  }),
  make("Machine", {
    id: "mach_1",
    alias: "victus",
    permissions: ["terminal"],
    state: "online",
    online: true,
    can_manage: true,
    can_maintain: true,
    device_type: "linux",
    device_type_detected: "linux",
    device_type_override: null,
    platform: "linux",
    architecture: "amd64",
    capabilities: hosting,
    tags: ["tag:ci", "tag:prod"],
  }),
  make("Machine", {
    id: "mach_2",
    alias: "old-laptop",
    state: "offline",
    online: false,
    last_seen_at: new Date(Date.now() - 5 * 86400_000).toISOString(),
    can_manage: true,
    can_maintain: true,
    device_type: "laptop",
    device_type_detected: "laptop",
    device_type_override: null,
    platform: "linux",
    architecture: "amd64",
  }),
]
const phoneMachine = make("Machine", {
  id: "mach_9",
  alias: "Pixel 6a",
  platform: "android",
  device_type: "phone",
  device_type_detected: "phone",
  device_type_override: null,
  state: "offline",
  online: false,
  can_manage: true,
  can_maintain: true,
  owner_account: "usr_1",
  last_seen_at: new Date(Date.now() - 2 * 3600_000).toISOString(),
  app: {
    model: "Google Pixel 6a",
    os_version: "16",
    app_version: "1.4.0",
    signed_in_at: new Date(Date.now() - 9 * 86400_000).toISOString(),
    waiting_files: 2,
    waiting_bytes: 3_400_000,
    waiting_on: ["apple"],
    waiting: [
      {
        id: "delivery_1",
        machine_id: "mach_1",
        machine_name: "apple",
        file_count: 2,
        total_bytes: 3_400_000,
        expires_at: new Date(Date.now() + 86400_000).toISOString(),
        machine_online: true,
        overdue: false,
      },
    ],
  },
})
machines.push(phoneMachine)
// Seen only through a rule: its details are empty, `reach` says what may be used.
machines.push(
  make("Machine", {
    id: "mach_8",
    alias: "shared-db",
    owner_account: "usr_2",
    state: "online",
    online: true,
    can_manage: false,
    can_maintain: false,
    reach: { ports: "5432", services: ["nas"], exit_node: false },
  }),
)
const list = synth({ $ref: "#/components/schemas/MachineListResponse" }).data
const fromSpec = (path) => {
  const schema = doc.paths[`/v1/${path}`]?.get?.responses?.["200"]?.content?.["application/json"]?.schema
  const envelope = schema?.$ref ? doc.components.schemas[schema.$ref.split("/").pop()] : schema
  return envelope && synth(envelope.properties?.data ?? envelope)
}
// What the machine measured to the two regions it is connected to; europe is not in its workspace pair, so it was never probed.
const latency = [
  { region: "india", name: "India", role: "edge", rtt_ms: 38, placement: "primary" },
  { region: "us", name: "US", role: "edge", rtt_ms: 340, placement: "backup" },
  { region: "india", name: "India", role: "relay", rtt_ms: 35 },
]
const asked = []
const renames = []
const patches = []
const sends = []
const inboxText = "ok  build finished\n".repeat(200)
const inboxFile = {
  id: "0123456789abcdef",
  name: "build-log.txt",
  size: inboxText.length,
  received_at: new Date(Date.now() - 3600_000).toISOString(),
}
const answers = (path, method, body) => {
  if (path === "machines/mach_9" && method === "PATCH") {
    const patch = JSON.parse(body)
    patches.push(patch)
    if (patch.alias !== undefined) {
      renames.push(patch.alias)
      phoneMachine.alias = patch.alias.trim()
    }
    if (patch.device_type !== undefined) {
      phoneMachine.device_type = patch.device_type || "phone"
      phoneMachine.device_type_override = patch.device_type || null
    }
  }
  if (path === `machines/mach_0/inbox/${inboxFile.id}/send`) {
    sends.push(JSON.parse(body).app_id)
    return { delivery_id: "delivery_1", machine_id: "mach_0" }
  }
  const found = machines.find((m) => path === `machines/${m.id}`)
  return (
    found ??
    {
      me: {
        id: "usr_1",
        email: "ana@example.test",
        display_name: "Ana",
        status: "active",
        role: "user",
        workos_subject: "sub_1",
      },
      workspaces: {
        items: [
          { id: "personal", name: "Personal", kind: "personal", role: "owner", default_access: { tunnels: "public" } },
        ],
      },
      announcements: { banner: null, notices: [], unread: 0 },
      "auth/csrf": { csrf_token: "stub" },
      machines: {
        ...list,
        items: machines,
        total: machines.length,
        // One page: the synthesised next_offset (0) would send every list reader round again.
        pagination: { ...list.pagination, total: machines.length, next_offset: null },
      },
      edges: {
        items: [
          { id: "europe", name: "Europe", status: "ready" },
          { id: "india", name: "India", status: "ready" },
          { id: "us", name: "US", status: "ready" },
        ],
        observed_at: new Date().toISOString(),
      },
      "machines/mach_0/network-latency": { items: latency },
      "tunnels/tunnel_1": make("Tunnel", {
        id: "tunnel_1",
        name: "a-long-tunnel-name-41",
        created_by_host_id: "mach_0",
        stable_endpoint: "https://a-long-tunnel-name-41.tunnel.example.test",
        lease: make("TunnelLease", {
          state: "ready",
          endpoint_state: "ready",
          deadline: new Date(Date.now() + 3_600_000).toISOString(),
        }),
      }),
      "machines/mach_0/browser-ticket": machineTicket("mach_0"),
      "machines/mach_0/front-desk": { port: 8080, scheme: "http" },
    }[path] ??
    fromSpec(path)
  )
}
const api = createServer((request, response) => {
  let body = ""
  request.on("data", (chunk) => (body += chunk))
  request.on("end", () => {
    const path = new URL(request.url, "http://x").pathname.replace(/^\/v1\//, "")
    asked.push(`${request.method} ${path} ${body}`)
    const data = answers(path, request.method, body)
    response.writeHead(data ? 200 : 404, { "content-type": "application/json" })
    response.end(JSON.stringify(data ? { data } : { error: { code: "not_found", message: "stub" } }))
  })
})
await new Promise((resolve) => api.listen(0, "127.0.0.1", resolve))
const apiPort = api.address().port
const port = await freePort()
const next = spawn("node", ["node_modules/next/dist/bin/next", "dev", "-p", String(port)], {
  env: {
    ...process.env,
    PAPERBOAT_SERVER_URL: `http://127.0.0.1:${apiPort}`,
    WORKOS_REDIRECT_URI: `http://127.0.0.1:${port}/auth/callback`,
    NEXT_TELEMETRY_DISABLED: "1",
  },
  stdio: "ignore",
})
let failed = 0
const check = (step, ok, detail = "") => {
  if (!ok) failed++
  console.log(`${ok ? "PASS" : "FAIL"}  ${step}${detail ? `  (${detail})` : ""}`)
}
// Screenshots leave the caret alone: Playwright hides it with a style on every input, and one written before React hydrates
// is a mismatch, whose badge in the dev server then lies over the app machine's row.
const shots = process.env.SHOTS
if (shots) mkdirSync(shots, { recursive: true })
let browser
try {
  const origin = `http://127.0.0.1:${port}`
  for (let i = 0; i < 120; i++) {
    if (
      await fetch(origin + "/auth/sign-in").then(
        () => true,
        () => false,
      )
    )
      break
    await new Promise((r) => setTimeout(r, 1000))
  }
  browser = await chromium.launch(process.env.PW_CHROMIUM ? { executablePath: process.env.PW_CHROMIUM } : {})
  for (const [size, viewport] of [
    ["desktop", { width: 1280, height: 900 }],
    ["phone", { width: 390, height: 844 }],
  ]) {
    for (const scheme of ["dark", "light"]) {
      const tag = `${size}-${scheme}`
      const context = await browser.newContext({ viewport, colorScheme: scheme })
      await context.addCookies([{ name: "pb-dev-session", value: "stub", url: origin }])
      await stubMachines(context, { inbox: { mach_0: [inboxFile] }, content: { [inboxFile.id]: inboxText } })
      const page = await context.newPage()
      page.setDefaultTimeout(15_000)
      try {
        await page.goto(origin + "/", { timeout: 120_000 })
        await page.waitForSelector("#machines-table tbody tr [data-device-type]", { timeout: 90_000 })
        // The finished page streams in hidden before it replaces the first one: for a moment the row is in the document twice.
        const phone = page.locator("#machines-table tbody tr", { hasText: "Pixel 6a" }).filter({ visible: true })
        await phone.waitFor()
        // Times are written in UTC until the browser takes over.
        const seen = await phone
          .getByLabel(/^Last seen .*hour/)
          .waitFor({ timeout: 30_000 })
          .then(
            () => true,
            () => false,
          )
        const icon = await phone.locator("[data-device-type]").getAttribute("data-device-type")
        const text = (await phone.innerText()).replace(/\s+/g, " ")
        check(`${tag}: the app machine row keeps its Phone device icon`, icon === "phone", icon)
        check(
          `${tag}: the app machine row has no "Paperboat app" placeholder and no address`,
          !text.includes("Paperboat app") && !/\d+\.\d+\.\d+\.\d+/.test(text),
          text,
        )
        check(`${tag}: the dot beside the app machine's name says when it was last seen`, seen, text)
        if (shots)
          await page.screenshot({ caret: "initial", path: `${shots}/machines-list-${tag}.png`, fullPage: true })

        // Send files on the app machine's row: the shared dialog with the app machine chosen.
        await phone.getByRole("button", { name: "Actions for Pixel 6a" }).click()
        await page.getByRole("menuitem", { name: "Send files" }).click()
        const send = page.getByRole("dialog")
        await send.locator("[data-destination=mach_9]").waitFor()
        const words = async () => (await send.innerText()).replace(/\s+/g, " ")
        check(
          `${tag}: the row's Send files has the app machine chosen, without a note about it`,
          /To Pixel 6a/.test(await words()) &&
            /Machine that keeps the files\s+apple/.test(await words()) &&
            !/keeps the files for up to/.test(await words()),
          await words(),
        )
        await send.getByRole("button", { name: "Add machine" }).click()
        const option = (name) => page.getByRole("option", { name: new RegExp(name) })
        await option("victus").waitFor()
        check(
          `${tag}: every machine is in the same list, one that takes no files with the reason and not choosable`,
          (await option("old-laptop").getAttribute("aria-disabled")) === "true" &&
            /Can’t receive files/.test(await option("old-laptop").innerText()) &&
            (await option("victus").getAttribute("aria-disabled")) !== "true",
        )
        if (shots) await page.screenshot({ caret: "initial", path: `${shots}/send-destinations-${tag}.png` })
        // Tags narrow the list, two of them to the machines with both; "Add all" adds what is left and the picker stays.
        if (size === "phone") await page.setViewportSize({ width: 360, height: 800 })
        const tagButton = (name) => page.getByRole("group", { name: "Tags" }).getByRole("button", { name, exact: true })
        const listed = async () => (await page.getByRole("option").allInnerTexts()).join(" | ").replace(/\s+/g, " ")
        const chips = () =>
          send.locator("[data-destination]").evaluateAll((all) => all.map((one) => one.dataset.destination).join(" "))
        check(
          `${tag}: without a tag every machine that can take files is in "Add all"`,
          /Add all 2/.test(await listed()),
        )
        await tagButton("prod").click()
        const prod = await listed()
        await tagButton("ci").focus()
        await page.keyboard.press("Enter")
        const both = await listed()
        check(
          `${tag}: one tag lists its machines, a second (by keyboard) only those with both`,
          /Add all 2/.test(prod) &&
            /apple/.test(prod) &&
            !/old-laptop/.test(prod) &&
            /victus/.test(both) &&
            !/apple/.test(both),
          `${prod} / ${both}`,
        )
        await tagButton("ci").click()
        const wide = await page.evaluate(() => document.documentElement.scrollWidth - window.innerWidth)
        check(`${tag}: the picker fits the page`, wide <= 0, String(wide))
        if (shots) await page.screenshot({ caret: "initial", path: `${shots}/send-tags-${tag}.png` })
        await option("Add all 2").click()
        check(
          `${tag}: "Add all" adds the tag's machines as chips and the picker stays open`,
          (await chips()) === "mach_0 mach_1 mach_9" && (await tagButton("prod").isVisible()),
          await chips(),
        )
        await page.keyboard.press("Escape")
        await send.getByRole("button", { name: "Remove apple" }).click()
        check(`${tag}: one machine of a tag can be taken out again`, (await chips()) === "mach_1 mach_9", await chips())
        await send.getByRole("button", { name: "Add machine" }).click()
        await page.locator("[data-destination-picker]").getByPlaceholder("Search machines").fill("app")
        await page.keyboard.press("Enter")
        check(
          `${tag}: a machine is found and added by keyboard`,
          (await chips()) === "mach_0 mach_1 mach_9",
          await chips(),
        )
        await page.keyboard.press("Escape")
        if (size === "phone") await page.setViewportSize(viewport)
        if (shots) await page.screenshot({ caret: "initial", path: `${shots}/send-files-${tag}.png` })
        await page.keyboard.press("Escape")
        await send.waitFor({ state: "detached" })
        // The row menu and its remove dialog, pictured.
        await phone.getByRole("button", { name: "Actions for Pixel 6a" }).click()
        await page.getByRole("menuitem", { name: "Remove machine" }).waitFor()
        if (shots) await page.screenshot({ caret: "initial", path: `${shots}/phone-menu-${tag}.png` })
        await page.getByRole("menuitem", { name: "Remove machine" }).click()
        await page.getByRole("alertdialog").or(page.getByRole("dialog")).waitFor()
        if (shots) await page.screenshot({ caret: "initial", path: `${shots}/phone-menu-remove-${tag}.png` })
        await page.keyboard.press("Escape")
        await page.getByRole("alertdialog").or(page.getByRole("dialog")).waitFor({ state: "detached" })
        // The app machine's icon is chosen with the computer's own Edit item and dialog.
        await phone.getByRole("button", { name: "Actions for Pixel 6a" }).click()
        await page.getByRole("menuitem", { name: "Edit" }).click()
        const edit = page.getByRole("dialog")
        await edit.getByRole("button", { name: "Icon" }).click()
        await page.getByRole("menuitemradio", { name: "Laptop" }).click()
        await edit.getByRole("button", { name: "Save" }).click()
        await edit.waitFor({ state: "detached" })
        const chosen = await phone
          .locator("[data-device-type=laptop]")
          .waitFor()
          .then(
            () => true,
            () => false,
          )
        check(
          `${tag}: the app machine's icon is changed from its menu and the row shows it`,
          chosen && JSON.stringify(patches.at(-1)) === '{"device_type":"laptop"}',
          JSON.stringify(patches.at(-1)),
        )
        phoneMachine.device_type = "phone"
        phoneMachine.device_type_override = null
        const terminalOf = async (name) => {
          await page
            .getByRole("button", { name: `Actions for ${name}` })
            .filter({ visible: true })
            .click()
          const off = await page.getByRole("menuitem", { name: "New terminal" }).getAttribute("aria-disabled")
          await page.keyboard.press("Escape")
          await page.getByRole("menu").waitFor({ state: "detached" })
          return off !== "true"
        }
        check(
          `${tag}: a machine's New terminal is in its menu, not on its row, and off while it is offline`,
          (await page.getByRole("button", { name: /^New terminal on / }).count()) === 0 &&
            (await terminalOf("apple")) &&
            !(await terminalOf("old-laptop")),
        )

        await phone.getByRole("link", { name: "Pixel 6a" }).click()
        await page.waitForURL(/\/machines\/mach_9/)
        const phonePage = page
          .getByRole("heading", { name: "Pixel 6a" })
          .locator("xpath=ancestor::div[contains(@class,'max-w-6xl')]")
        await phonePage.waitFor()
        const phoneText = (await phonePage.innerText()).replace(/\s+/g, " ")
        check(
          `${tag}: the app machine page has its Details and Remove machine, and nothing it does not have`,
          /Model Google Pixel 6a/.test(phoneText) &&
            /OS Android 16/.test(phoneText) &&
            /Version 1\.4\.0/.test(phoneText) &&
            /Transfers 2 files to Pixel 6a 3\.\d MB · Waiting for Pixel 6a/.test(phoneText) &&
            /Machine ID mach_9/.test(phoneText) &&
            /Remove machine/.test(phoneText) &&
            !/Network|Terminals|Tunnels|Edge/.test(phoneText),
          phoneText,
        )
        if (shots) await page.screenshot({ caret: "initial", path: `${shots}/phone-page-${tag}.png`, fullPage: true })
        await phonePage.getByRole("button", { name: "Remove machine" }).click()
        await page.getByRole("alertdialog").or(page.getByRole("dialog")).waitFor()
        if (shots) await page.screenshot({ caret: "initial", path: `${shots}/phone-page-remove-${tag}.png` })
        await page.keyboard.press("Escape")
        await page.getByRole("alertdialog").or(page.getByRole("dialog")).waitFor({ state: "detached" })
        // The app machine is not connected (the page check above read it waiting); once it is, the row says sending.
        phoneMachine.online = true
        const connected = await phonePage
          .getByText("Sending to Pixel 6a")
          .waitFor({ timeout: 10_000 })
          .then(
            () => true,
            () => false,
          )
        check(`${tag}: a send to a phone that connects reads as sending`, connected)
        const waiting = phoneMachine.app.waiting
        phoneMachine.app.waiting = []
        const collected = await phonePage
          .getByText("Sending to Pixel 6a")
          .waitFor({ state: "detached", timeout: 10_000 })
          .then(
            () => true,
            () => false,
          )
        check(`${tag}: the row of a collected send goes by itself within seconds`, collected)
        phoneMachine.app.waiting = waiting
        phoneMachine.online = false
        await page.getByRole("button", { name: "Edit name" }).click()
        await page.getByLabel("Name").fill("  Kitchen phone ")
        if (shots) await page.screenshot({ caret: "initial", path: `${shots}/phone-rename-${tag}.png` })
        await page.getByLabel("Name").press("Enter")
        await page.getByRole("heading", { name: "Kitchen phone" }).waitFor()
        check(
          `${tag}: renaming sends the typed name and the page shows the kept one`,
          renames.at(-1) === "Kitchen phone",
          JSON.stringify(renames.at(-1)),
        )
        phoneMachine.alias = "Pixel 6a"

        // Read at its first appearance: it must not show as a computer's page while it loads.
        await page.goto(origin + "/", { timeout: 120_000 })
        await page
          .locator("#machines-table tbody tr", { hasText: "shared-db" })
          .filter({ visible: true })
          .getByRole("link", { name: "shared-db" })
          .click()
        const reachPage = page
          .getByRole("heading", { name: "shared-db" })
          .locator("xpath=ancestor::div[contains(@class,'max-w-6xl')]")
        await reachPage.waitFor()
        const reachText = (await reachPage.innerText()).replace(/\s+/g, " ")
        check(
          `${tag}: a machine open only by a rule shows what you may use, and none of a computer's buttons and tabs`,
          /You may use Port 5432 · nas/.test(reachText) && !/New terminal|Share|Overview|Logs/.test(reachText),
          reachText,
        )

        // An Inbox is read from its machine over the encrypted channel: the server hears of no file name and no content.
        asked.length = 0
        await page.goto(origin + "/files?machine=mach_0", { timeout: 120_000 })
        const [download] = await Promise.all([
          page.waitForEvent("download"),
          page.getByTitle(`Download ${inboxFile.name}`).click(),
        ])
        check(
          `${tag}: a file downloads from the machine under its own name, whole`,
          download.suggestedFilename() === inboxFile.name && readFileSync(await download.path(), "utf8") === inboxText,
          download.suggestedFilename(),
        )
        check(
          `${tag}: the server issued a ticket and heard no file name`,
          asked.some((one) => one.startsWith("POST machines/mach_0/browser-ticket")) &&
            !asked.some((one) => one.includes(inboxFile.name)),
          asked.filter((one) => one.includes("inbox")).join(" | "),
        )
        // A file already on a machine: that machine holds it for the app machine, nothing goes through the browser.
        await page.getByRole("button", { name: `Actions for ${inboxFile.name}` }).click()
        await page.getByRole("menuitem", { name: "Send to" }).click()
        const sendTo = page.getByRole("dialog")
        await sendTo.getByRole("button", { name: "Choose machine" }).click()
        check(
          `${tag}: Send to… does not offer the machine the file is on`,
          (await page.getByRole("option", { name: /apple/ }).count()) === 0,
        )
        await page.getByRole("option", { name: /Pixel 6a/ }).click()
        if (shots) await page.screenshot({ caret: "initial", path: `${shots}/send-inbox-file-${tag}.png` })
        // The picker stays open; on a phone it is part of the dialog, and Send is in reach below it.
        if (size === "phone")
          check(`${tag}: the open picker leaves Send free`, await page.locator("[data-destination-picker]").isVisible())
        else await page.keyboard.press("Escape")
        await sendTo.getByRole("button", { name: "Send", exact: true }).click()
        await sendTo.getByText("Sending 1 file to Pixel 6a.").waitFor()
        check(`${tag}: the machine is asked to hold the file for that app machine`, sends.at(-1) === "mach_9")
        if (shots) await page.screenshot({ caret: "initial", path: `${shots}/send-inbox-done-${tag}.png` })
        await sendTo.getByRole("button", { name: "Done" }).click()

        await page.goto(origin + "/machines/mach_0", { timeout: 120_000 })
        await page.waitForURL(/\/machines\/mach_0/)
        await page.getByRole("heading", { name: "apple" }).waitFor()
        await page.getByText("Front desk").first().waitFor()
        const body = (await page.locator("main, body").first().innerText()).replace(/\s+/g, " ")
        check(
          `${tag}: no "No tags" text and no meta line under the name`,
          !body.includes("No tags") && !/Connected\s+macOS/.test(body),
          "",
        )
        check(
          `${tag}: the status is a dot beside the name`,
          (await page.locator("h1 ~ span span[aria-label]").count()) === 1,
          "",
        )
        check(`${tag}: tags show once`, (await page.locator('a[href*="tag%3Aprod"]').count()) === 1, "")
        check(
          `${tag}: Details has Front desk and no Workspace row`,
          (await page.locator("dt", { hasText: "Front desk" }).count()) === 1 &&
            (await page.locator("dt", { hasText: /^Workspace$/ }).count()) === 0,
          "",
        )
        const address = page.locator("dt", { hasText: "Address" }).locator("xpath=following-sibling::dd[1]")
        check(
          `${tag}: one address is plain text with a copy button, not a menu`,
          (await address.locator("button[aria-haspopup]").count()) === 0 &&
            (await address.getByRole("button").count()) >= 1,
          "",
        )
        const tiles = page.locator("h3:has-text('Edge regions') + div > div")
        await page.locator("h3:has-text('Edge regions') + div", { hasText: "38 ms" }).waitFor()
        await page
          .getByText("http on 8080")
          .first()
          .waitFor()
          .catch(() => {})
        await page.evaluate(() => window.scrollTo(0, 0))
        if (shots) await page.screenshot({ caret: "initial", path: `${shots}/machine-top-${tag}.png` })
        const tileWords = await tiles.evaluateAll((nodes) => nodes.map((node) => node.innerText.replace(/\s+/g, " ")))
        check(
          `${tag}: only the two edges in use, fastest first, neither primary nor backup`,
          tileWords.length === 2 &&
            /India.*38 ms/.test(tileWords[0]) &&
            /US.*340 ms/.test(tileWords[1]) &&
            !/primary|backup/i.test(tileWords.join()) &&
            !tileWords.join().includes("Europe"),
          tileWords.join(" | "),
        )
        if (shots) {
          await page.getByRole("heading", { name: "Network" }).scrollIntoViewIfNeeded()
          await page.screenshot({ caret: "initial", path: `${shots}/machine-network-${tag}.png` })
        }
        const [share, terminal] = await Promise.all(
          ["Share", "New terminal"].map((name) =>
            page.locator("main:visible, body").last().getByRole("button", { name, exact: true }).first().boundingBox(),
          ),
        )
        check(
          `${tag}: Share and New terminal stay together on one line`,
          Boolean(share && terminal) && share.y === terminal.y,
          `${share?.y} ${terminal?.y}`,
        )

        await page.goto(origin + "/files", { timeout: 120_000 })
        // Found and measured in one go: the server's page may replace the field in between.
        const [needs, has] = await page
          .waitForFunction(() => {
            const input = [...document.querySelectorAll("input[placeholder='Search machines']")].find((each) =>
              each.checkVisibility({ visibilityProperty: true }),
            )
            if (!input) return false
            const style = getComputedStyle(input)
            const pen = document.createElement("canvas").getContext("2d")
            pen.font = style.font
            return [
              pen.measureText(input.placeholder).width,
              input.clientWidth - parseFloat(style.paddingLeft) - parseFloat(style.paddingRight),
            ]
          })
          .then((measured) => measured.jsonValue())
        check(`${tag}: Files shows its whole search hint`, needs <= has, `${needs} in ${has}`)
        if (shots) await page.screenshot({ caret: "initial", path: `${shots}/files-${tag}.png` })

        await page.goto(origin + "/tunnels/tunnel_1/inspect", { timeout: 120_000 })
        const bar = page.locator("header:visible").first()
        await bar.getByRole("link", { name: /a-long-tunnel/ }).waitFor()
        // Measured in one go on the header that shows: the server's page may replace it between two reads.
        const [width, end, bell] = await page
          .waitForFunction(() => {
            const path = [...document.querySelectorAll("header nav[aria-label=breadcrumb]")].find((each) =>
              each.checkVisibility({ visibilityProperty: true }),
            )
            const last = [...(path?.querySelectorAll("[data-slot=breadcrumb-page]") ?? [])]
              .at(-1)
              ?.getBoundingClientRect()
            return (
              last?.width &&
              path.querySelector("a[href*='/tunnels/tunnel_1']") && [
                last.width,
                last.right,
                path.nextElementSibling.getBoundingClientRect().x,
              ]
            )
          })
          .then((measured) => measured.jsonValue())
        check(
          `${tag}: the path of a page below a tunnel fits beside the bell, its own name whole`,
          width > 55 && end <= bell,
          `${end} ${bell}`,
        )
        if (shots) await page.screenshot({ caret: "initial", path: `${shots}/requests-${tag}.png` })
      } catch (error) {
        check(`${tag}: steps ran`, false, String(error.message ?? error).split("\n")[0])
        if (shots) await page.screenshot({ caret: "initial", path: `${shots}/failed-${tag}.png` }).catch(() => {})
      }
      await context.close()
    }
  }
} finally {
  await browser?.close()
  next.kill("SIGTERM")
  api.close()
}
console.log(failed ? `${failed} failed` : "all passed")
process.exit(failed ? 1 : 0)
