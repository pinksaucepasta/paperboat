// Browser check of the per-record DNS status on a custom domain's panel (Network page > Domains). It runs the console from this
// checkout against a small stub control plane (no real server, nothing is sent or changed) and walks the domain states:
//   healthy (every record verified), wrong (DNS answers something other than the target), missing (routing CNAME missing),
//   checking (nothing looked up yet), own (workspace with own edges: CNAME/ALIAS to own-<hex>.<base> plus a region CNAME, no A/AAAA),
//   and own-waiting (own edges not reachable yet: routing_note, no routing records). The optional root-domain record is
//   `not_checked` in the first four and `own`: it shows as optional.
// usage: node scripts/check-dns-status.mjs          PW_MODULE=<playwright-core index.js> PW_CHROMIUM=<chrome path> when not installed
// It starts `next dev` on a free port with PAPERBOAT_SERVER_URL pointing at the stub. Exits 1 when a step fails.
// LIVE MODE (read-only, set ORIGIN, or LIVE=1): no stub and no `next dev`; ORIGIN=<real console> DOMAIN=<real test domain>
// STATE=<storage state of the signed-in test account> (or EMAIL + PASSWORD_FILE, the stored WorkOS password) [EXPECT_HEALTH=healthy]
// node scripts/check-dns-status.mjs. It opens the domain's panel on the Network page and checks the real badges; see scripts/dns-live.mjs.
import { createServer } from "node:http"
import { spawn } from "node:child_process"
import { createServer as net } from "node:net"
import * as live from "./dns-live.mjs"

const playwright = await import(process.env.PW_MODULE ?? "playwright-core")
const chromium = playwright.chromium ?? playwright.default.chromium
const freePort = () =>
  new Promise((resolve) => {
    const s = net().listen(0, "127.0.0.1", () => {
      const { port } = s.address()
      s.close(() => resolve(port))
    })
  })

if (live.liveMode()) {
  const cfg = live.liveConfig()
  let bad = 0
  const verdict = (step, ok, detail = "") => {
    if (!ok) bad++
    console.log(`${ok ? "PASS" : "FAIL"}  ${step}${detail ? `  (${detail})` : ""}`)
  }
  const lbrowser = await live.launch(playwright)
  try {
    for (const [name, width] of [
      ["desktop", 1440],
      ["phone", 390],
    ]) {
      const context = await live.signedInContext(lbrowser, cfg, { width, height: 900 })
      const { page, panel, why } = await live.openDomainPanel(context, cfg)
      verdict(`live/${name}: the panel of ${cfg.domain} opens`, Boolean(panel), why)
      if (!panel) {
        await context.close()
        continue
      }
      const r = await live.readPanel(panel)
      verdict(
        `live/${name}: the header pill is a known DNS health`,
        live.HEALTHS.includes(r.health) && r.healthText === live.LABELS[r.health],
        `${r.health} ${r.healthText}`,
      )
      if (cfg.expect)
        verdict(`live/${name}: the header pill is ${cfg.expect}`, r.health === cfg.expect, String(r.health))
      verdict(
        `live/${name}: every record pill is a known status`,
        r.pills.length > 0 && live.knownPills(r.pills),
        r.pills.join(),
      )
      verdict(
        `live/${name}: the header pill agrees with the record pills`,
        live.healthAgreesWithPills(r.health, r.pills),
        `${r.health} vs ${r.pills.join()}`,
      )
      if (r.health === "healthy")
        verdict(`live/${name}: a healthy domain has no problem notes`, r.notes.length === 0, r.notes.join(" | "))
      // A bad verification record is explained by the domain's own failure message, not a per-record note: only routing records carry notes.
      if (
        r.records.some((x) => x.purpose !== "verification" && (x.status === "wrong_address" || x.status === "missing"))
      )
        verdict(`live/${name}: a bad routing record is explained by a note`, r.notes.length > 0, r.notes.join(" | "))
      verdict(
        `live/${name}: every name and value has a copy button`,
        r.copies === 2 * r.records.length,
        `${r.copies} buttons, ${r.records.length} records`,
      )
      const overflow = await page.evaluate(
        () => document.documentElement.scrollWidth - document.documentElement.clientWidth,
      )
      verdict(`live/${name}: no horizontal overflow`, overflow <= 0, `${overflow}px`)
      if (process.env.SHOTS) await page.screenshot({ path: `${process.env.SHOTS}/dns-live-${name}.png` })
      await context.close()
    }
  } finally {
    await lbrowser.close()
  }
  console.log(bad ? `${bad} failed` : "all passed")
  process.exit(bad ? 1 : 0)
}

const HOST = "shop.example.test"
const A = "203.0.113.10"
const STRAY = "198.51.100.7"
const CF_IP = "104.21.1.2"
const CLOUDFLARE_LINE = "On Cloudflare, set them to DNS only (gray cloud)."
const CLOUDFLARE_PROXIED = "This record is proxied by Cloudflare. Set it to DNS only (gray cloud)."
const rec = (
  name,
  type,
  value,
  purpose,
  record_status,
  observed_values,
  required = purpose !== "apex_routing",
  note = undefined,
) => ({
  name,
  type,
  value,
  purpose,
  required,
  record_status,
  observed_values,
  ...(note ? { note } : {}),
})
const verification = (status) =>
  rec(
    `_acme-challenge.${HOST}`,
    "CNAME",
    "token.challenge.example.test",
    "verification",
    status,
    status === "pending" ? [] : ["token.challenge.example.test"],
  )
const OWN_TARGET = "own-0123456789abcdef0123456789abcdef.example.test"
const VALUE = OWN_TARGET
const OWN_REGION = "own-eu-1a2b3c4d.example.test"
const WAITING_NOTE =
  "None of your own nodes can be reached from the internet yet, so the records that send visitors to them are not listed. A new node is checked within a minute; its page under Network shows which ports are closed."
const ADD = `Add it as ALIAS, ANAME or flattened CNAME. If your DNS provider refuses this for @, use www.${HOST} and forward ${HOST} to it, or move the domain's DNS to a provider that allows it.`
// The root record with the line the server wrote for its state.
const root = (status, apex_note, observed = [], required = false, value = VALUE) => ({
  ...rec(HOST, "ANAME", value, "apex_routing", status, observed, required),
  apex_note,
})
const apex = [root("not_checked", ADD)]
const scenarios = {
  healthy: {
    health: "healthy",
    records: [verification("verified"), rec(`*.${HOST}`, "CNAME", VALUE, "routing", "verified", [VALUE]), ...apex],
  },
  wrong: {
    health: "wrong_address",
    records: [verification("verified"), rec(`*.${HOST}`, "CNAME", VALUE, "routing", "wrong_address", [STRAY]), ...apex],
  },
  proxied: {
    health: "wrong_address",
    records: [
      verification("verified"),
      rec(`*.${HOST}`, "CNAME", VALUE, "routing", "wrong_address", [CF_IP], true, CLOUDFLARE_PROXIED),
      ...apex,
    ],
  },
  missing: {
    health: "missing",
    records: [verification("verified"), rec(`*.${HOST}`, "CNAME", VALUE, "routing", "missing", []), ...apex],
  },
  missing: {
    health: "missing",
    records: [verification("verified"), rec(`*.${HOST}`, "CNAME", VALUE, "routing", "missing", []), ...apex],
  },
  checking: {
    health: "checking",
    records: [verification("pending"), rec(`*.${HOST}`, "CNAME", VALUE, "routing", "pending", []), ...apex],
  },
  own: {
    health: "healthy",
    own: true,
    records: [
      verification("verified"),
      rec(`*.${HOST}`, "CNAME", OWN_TARGET, "routing", "verified", [OWN_TARGET]),
      rec(`eu.${HOST}`, "CNAME", OWN_REGION, "region_routing", "verified", [OWN_REGION], false),
      root("not_checked", ADD, [], false, OWN_TARGET),
    ],
  },
  "own-waiting": {
    health: "healthy",
    waiting: true,
    routing_note: WAITING_NOTE,
    records: [verification("verified")],
  },
}
// A root name a tunnel uses, in each of its states: [status, domain health, pill, the server's line, what DNS answers].
for (const [status, health, label, note, observed] of [
  ["verified", "healthy", "Verified", `${HOST} is connected.`, [A]],
  ["missing", "missing", "Missing", ADD, []],
  [
    "wrong_address",
    "wrong_address",
    "Wrong address",
    `DNS returns ${STRAY} for this name. It needs only the ALIAS, ANAME or flattened CNAME to ${VALUE}: remove any A or AAAA record you added there.`,
    [STRAY],
  ],
  ["proxied", "wrong_address", "Wrong address", CLOUDFLARE_PROXIED, [CF_IP]],
  [
    "root_cname",
    "healthy",
    "CNAME on root",
    `${HOST} has a plain CNAME at its root. It opens, but this breaks the domain's e-mail and other records: use ALIAS, ANAME or flattened CNAME instead, or use www.${HOST} and forward ${HOST} to it.`,
    [A],
  ],
  [
    "pending",
    "checking",
    "Checking",
    "DNS did not answer our question, so this record is not checked yet. Nothing is wrong on your side; it is asked again.",
    [],
  ],
])
  scenarios[`root-${status}`] = {
    health,
    root: { label, note },
    records: [
      verification("verified"),
      rec(`*.${HOST}`, "CNAME", VALUE, "routing", "verified", [VALUE]),
      root(status === "proxied" ? "wrong_address" : status, note, observed, true),
    ],
  }
let state = "healthy"
const domain = () => ({
  id: "wsd_000000000001",
  hostname: HOST,
  workspace: "personal",
  purpose: "tunnels",
  state: "verified",
  observed_records: [],
  next_check_at: new Date(Date.now() + 60_000).toISOString(),
  last_checked_at: new Date().toISOString(),
  certificate: { state: "ready", expires_at: new Date(Date.now() + 60 * 86400_000).toISOString() },
  used_by: [],
  used_by_others: 0,
  created_at: new Date().toISOString(),
  records: scenarios[state].records,
  dns_health: scenarios[state].health,
  ...(scenarios[state].routing_note ? { routing_note: scenarios[state].routing_note } : {}),
})
const api = createServer((request, response) => {
  const path = new URL(request.url, "http://x").pathname.replace(/^\/v1\//, "")
  const answers = {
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
    domains: { items: [domain()], total: 1, pagination: { limit: 50, offset: 0, total: 1, next_offset: null } },
    announcements: { banner: null, notices: [], unread: 0 },
  }
  const data = answers[path]
  response.writeHead(data ? 200 : 404, { "content-type": "application/json" })
  response.end(JSON.stringify(data ? { data } : { error: { code: "not_found", message: "stub" } }))
})
await new Promise((resolve) => api.listen(0, "127.0.0.1", resolve))
const apiPort = api.address().port
const port = await freePort()
const next = spawn("bunx", ["next", "dev", "-p", String(port)], {
  detached: true,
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
const squash = (text) => text.replace(/\s+/g, " ")
const shotPair = async (page, name) => {
  if (!process.env.SHOTS) return
  const size = page.viewportSize()
  for (const [suffix, view] of [
    ["1280", { width: 1280, height: 800 }],
    ["360", { width: 360, height: 780 }],
  ]) {
    await page.setViewportSize(view)
    for (const colorScheme of ["dark", "light"]) {
      await page.emulateMedia({ colorScheme })
      await page.waitForTimeout(300)
      await page.screenshot({ path: `${process.env.SHOTS}/${name}-${suffix}-${colorScheme}.png` })
    }
  }
  await page.setViewportSize(size)
}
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
  for (const [name, width] of [
    ["desktop", 1440],
    ["phone", 390],
  ]) {
    for (const s of Object.keys(scenarios)) {
      state = s
      const context = await browser.newContext({ viewport: { width, height: 900 } })
      await context.addCookies([{ name: "pb-dev-session", value: "stub", url: origin }])
      await context.grantPermissions(["clipboard-read", "clipboard-write"], { origin }).catch(() => {})
      const page = await context.newPage()
      const seen = []
      page.on("pageerror", (error) => seen.push(`pageerror ${error.message.slice(0, 200)}`))
      page.on(
        "response",
        (response) => response.status() >= 400 && seen.push(`${response.status()} ${new URL(response.url()).pathname}`),
      )
      await page.goto(`${origin}/network/domains`, { timeout: 120_000 })
      // The row comes with the page, before React listens: a click counts only once it does.
      await page.waitForFunction(
        (name) =>
          [...document.querySelectorAll("button")].some(
            (b) => b.textContent.trim() === name && Object.keys(b).some((k) => k.startsWith("__reactProps")),
          ),
        HOST,
        { timeout: 60_000 },
      )
      const clicked = await page
        .getByRole("button", { name: HOST, exact: true })
        .click({ timeout: 60_000 })
        .then(
          () => "",
          (error) => error.message.split("\n")[0],
        )
      const panel = await page
        .waitForSelector('[data-slot="sheet-content"]', { timeout: clicked ? 1_000 : 60_000 })
        .catch(() => null)
      const why = panel
        ? ""
        : `${clicked || "clicked, no panel"} at ${page.url()}: ${squash(
            (
              await page
                .locator("body")
                .innerText()
                .catch(() => "")
            ).slice(0, 300),
          )} | ${[...new Set(seen)].join(", ")}`
      check(`${name}/${s}: the domain's panel opens`, Boolean(panel), why)
      if (!panel) {
        if (process.env.SHOTS) await page.screenshot({ path: `${process.env.SHOTS}/dns-${name}-${s}-fail.png` })
        await context.close()
        continue
      }
      const text = squash(await panel.innerText())
      check(`${name}/${s}: mentions Cloudflare DNS only`, text.includes(CLOUDFLARE_LINE), text)
      const expectRoot = scenarios[s].root
      if (expectRoot) {
        const hasToggle = (await panel.$$("[data-dns-record=apex_routing] [data-slot='collapsible-trigger']")).length
        check(`${name}/${s}: a used root record stands open`, hasToggle === 0, `toggles=${hasToggle}`)
        const shown = squash(await panel.$eval("[data-dns-record=apex_routing]", (e) => e.innerText))
        check(
          `${name}/${s}: the root record says ${expectRoot.label} and its line`,
          shown.includes(expectRoot.label) && shown.includes(expectRoot.note),
          shown,
        )
        if (process.env.SHOTS) await page.screenshot({ path: `${process.env.SHOTS}/dns-${name}-${s}.png` })
        await context.close()
        continue
      }
      const health = await panel.$eval("[data-dns-health]", (e) => e.getAttribute("data-dns-health"))
      const healthText = squash(await panel.$eval("[data-dns-health]", (e) => e.innerText))
      const pills = await panel.$$eval("[data-dns-record] [data-dns-status]", (e) =>
        e.map((p) => p.getAttribute("data-dns-status")),
      )
      const notes = await panel.$$eval("[data-dns-note]", (e) => e.map((n) => n.innerText.replace(/\s+/g, " ")))
      const expectHealth = {
        healthy: ["healthy", "Healthy"],
        wrong: ["wrong_address", "Wrong address"],
        proxied: ["wrong_address", "Wrong address"],
        missing: ["missing", "Missing"],
        checking: ["checking", "Checking"],
        own: ["healthy", "Healthy"],
        "own-waiting": ["healthy", "Healthy"],
      }[s]
      check(
        `${name}/${s}: the header pill says ${expectHealth[1]}`,
        health === expectHealth[0] && healthText === expectHealth[1],
        `${health} ${healthText}`,
      )
      if (scenarios[s].waiting) {
        const shownNote = await panel
          .$eval("[data-dns-routing-note]", (e) => e.innerText.replace(/\s+/g, " "))
          .catch(() => "")
        check(`${name}/${s}: shows the routing note`, shownNote === WAITING_NOTE, shownNote)
        check(
          `${name}/${s}: lists no routing or apex records`,
          (await panel.$$("[data-dns-record=routing], [data-dns-record=apex_routing]")).length === 0,
        )
        const types = await panel.$$eval("[data-dns-record] dt + dd", (els) => els.map((e) => e.innerText.trim()))
        check(`${name}/${s}: has no A or AAAA record`, !types.includes("A") && !types.includes("AAAA"), types.join())
        const copies = await panel.$$eval("button[aria-label^='Copy']", (b) => b.length)
        check(`${name}/${s}: every name and value has a copy button`, copies === 2, `${copies}`)
        const overflow = await page.evaluate(
          () => document.documentElement.scrollWidth - document.documentElement.clientWidth,
        )
        check(`${name}/${s}: no horizontal overflow`, overflow <= 0, `${overflow}px`)
        if (process.env.SHOTS) await page.screenshot({ path: `${process.env.SHOTS}/dns-${name}-${s}.png` })
        await context.close()
        continue
      }
      check(
        `${name}/${s}: the root-domain record is shown as optional`,
        (await panel.$$("[data-dns-record=apex_routing]")).length === 1 &&
          text.includes(`Optional: only to use ${HOST} itself`),
      )
      const expectPills = {
        healthy: "verified,verified",
        wrong: "verified,wrong_address",
        proxied: "verified,wrong_address",
        missing: "verified,missing",
        checking: "pending,pending",
        own: "verified,verified,verified",
      }[s]
      check(`${name}/${s}: each record has its own pill`, pills.join() === expectPills, pills.join())
      const apexTrigger = await panel.$("[data-dns-record=apex_routing] [data-slot='collapsible-trigger']")
      const apexClosed =
        Boolean(apexTrigger) &&
        (await apexTrigger.getAttribute("aria-expanded")) === "false" &&
        (await panel.$$("[data-dns-apex-note]")).length === 0
      check(`${name}/${s}: the optional root record starts collapsed`, apexClosed)
      const closedCopies = s === "own" ? 6 : 4
      const copiesClosed = await panel.$$eval("button[aria-label^='Copy']", (b) => b.length)
      check(`${name}/${s}: collapsed root hides its copy buttons`, copiesClosed === closedCopies, `${copiesClosed}`)
      if (s === "healthy" && name === "desktop") await shotPair(page, "dns-closed")
      if (s === "proxied" && name === "desktop") await shotPair(page, "dns-proxied")
      if (apexTrigger) {
        await apexTrigger.click()
        await panel.waitForSelector("[data-dns-apex-note]")
      }
      const apexNote = squash(await panel.$eval("[data-dns-apex-note]", (e) => e.innerText))
      check(`${name}/${s}: before the record exists, the root record says how to add it`, apexNote === ADD, apexNote)
      const labels = {
        healthy: "Verified",
        wrong: "Wrong address",
        proxied: "Wrong address",
        missing: "Missing",
        checking: "Checking",
        own: "Verified",
      }[s]
      check(`${name}/${s}: the pill says ${labels}`, new RegExp(labels).test(text))
      const greenDot = await panel.$$eval(".bg-success.rounded-full", (dots) => dots.length)
      check(
        `${name}/${s}: the header dot is green only when DNS is healthy`,
        (health === "healthy") === greenDot > 0,
        `health=${health}, greenDot=${greenDot}`,
      )
      if (s === "own") {
        const types = await panel.$$eval("[data-dns-record] dt + dd", (els) => els.map((e) => e.innerText.trim()))
        check(`${name}/${s}: has no A or AAAA record`, !types.includes("A") && !types.includes("AAAA"), types.join())
        const routingText = squash(await panel.$eval("[data-dns-record=routing]", (e) => e.innerText))
        check(
          `${name}/${s}: points at the workspace's own name`,
          routingText.includes("CNAME") && routingText.includes(OWN_TARGET),
          routingText,
        )
        const regionText = squash(await panel.$eval("[data-dns-record=region_routing]", (e) => e.innerText))
        check(
          `${name}/${s}: lists the region CNAME`,
          regionText.includes("CNAME") && regionText.includes(OWN_REGION),
          regionText,
        )
        check(`${name}/${s}: no problem notes`, notes.length === 0, notes.join(" | "))
      } else if (s === "wrong") {
        check(
          `${name}/${s}: it names the stray value and says to change it`,
          notes.some((n) => n === `DNS returns ${STRAY} for this name. Change the record to ${VALUE}.`),
          notes.join(" | "),
        )
      } else if (s === "proxied") {
        check(
          `${name}/${s}: it shows the Cloudflare proxy note`,
          notes.some((n) => n === CLOUDFLARE_PROXIED),
          notes.join(" | "),
        )
      } else if (s === "missing") {
        check(
          `${name}/${s}: it says names work once the record is in DNS`,
          notes.length === 1 && /work once it is/.test(notes[0]),
          notes.join(" | "),
        )
      } else {
        check(`${name}/${s}: no problem notes`, notes.length === 0, notes.join(" | "))
      }
      const wantCopies = s === "own" ? 8 : 6
      const copies = await panel.$$eval("button[aria-label^='Copy']", (b) => b.length)
      check(`${name}/${s}: every name and value has a copy button`, copies === wantCopies, `${copies}`)
      if (s === "healthy" && name === "desktop") {
        await (await panel.$$("button[aria-label='Copy value']"))[1].click()
        const copied = await page.evaluate(() => navigator.clipboard.readText()).catch(() => "")
        check(`${name}/${s}: the copy button copies the value`, copied === VALUE, copied)
      }
      const overflow = await page.evaluate(
        () => document.documentElement.scrollWidth - document.documentElement.clientWidth,
      )
      check(`${name}/${s}: no horizontal overflow`, overflow <= 0, `${overflow}px`)
      if (process.env.SHOTS) await page.screenshot({ path: `${process.env.SHOTS}/dns-${name}-${s}.png` })
      await context.close()
    }
  }
} finally {
  await browser?.close()
  try {
    process.kill(-next.pid, "SIGTERM")
  } catch {}
  api.close()
}
console.log(failed ? `${failed} failed` : "all passed")
process.exit(failed ? 1 : 0)
