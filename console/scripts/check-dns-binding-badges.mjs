// Browser check that a lasting and a temporary tunnel's own domain show the same DNS badge as its entry in the Domains list: the entry
// with the same name or, for a name under a listed domain, that domain. Without an entry it offers to add the domain.
// It runs the console from this checkout against a stub control plane (no real server, nothing is sent or changed) with six states:
// healthy, wrong address (a stray value in DNS), missing (routing CNAME absent from DNS), own (own-edge workspace CNAMEs),
// ownwaiting (own edges not reachable yet: routing_note, no routing records), and not added (no list entry).
// usage: node scripts/check-dns-binding-badges.mjs     PW_MODULE=<playwright-core index.js> PW_CHROMIUM=<chrome path> when not installed
// Exits 1 when a step fails.
// LIVE MODE (read-only, set ORIGIN, or LIVE=1): no stub and no `next dev`; ORIGIN=<real console> DOMAIN=<real test domain, with at least
// one tunnel bound to a name under it> STATE=<storage state of the signed-in test account> (or EMAIL + PASSWORD_FILE, the stored
// WorkOS password) [EXPECT_HEALTH=healthy] node scripts/check-dns-binding-badges.mjs. It reads the domain's badge in the Domains list, then
// the badge on every tunnel page that the domain's "Used by" list names, and requires them to agree.
import { createServer } from "node:http"
import { readFileSync } from "node:fs"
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
    const context = await live.signedInContext(lbrowser, cfg, { width: 1280, height: 900 })
    const { panel, why } = await live.openDomainPanel(context, cfg)
    verdict(`live/domains list: the entry of ${cfg.domain} opens`, Boolean(panel), why)
    if (panel) {
      const r = await live.readPanel(panel)
      verdict(
        `live/domains list: the entry shows a known DNS health`,
        live.HEALTHS.includes(r.health),
        String(r.health),
      )
      if (cfg.expect)
        verdict(`live/domains list: the entry says ${cfg.expect}`, r.health === cfg.expect, String(r.health))
      verdict(
        `live/domains list: a tunnel is bound under the domain`,
        r.tunnelLinks.length > 0,
        "the test domain's Used by list is empty: bind a tunnel name under it",
      )
      const pages = r.tunnelLinks.map((href) => ["tunnel", href])
      for (const [kind, path] of pages) {
        const page = await context.newPage()
        await page.goto(`${cfg.origin}${path}`, { timeout: 120_000 })
        // Healthy DNS shows no badge.
        if (r.health === "healthy") {
          await page
            .getByText(cfg.domain)
            .filter({ visible: true })
            .first()
            .waitFor({ timeout: 60_000 })
            .catch(() => {})
          await page.waitForTimeout(3000)
          verdict(
            `live/${kind} ${path}: no DNS badge while the Domains list says healthy`,
            (await page.locator("[data-dns-health], [data-dns-not-added]").count()) === 0,
          )
          await page.close()
          continue
        }
        const first = await page.waitForSelector("[data-dns-health]", { timeout: 60_000 }).catch(() => null)
        verdict(
          `live/${kind} ${path}: the domain row shows a DNS badge`,
          Boolean(first),
          first
            ? ""
            : live.squash(
                (
                  await page
                    .locator("main")
                    .innerText()
                    .catch(() => "")
                ).slice(0, 300),
              ),
        )
        if (first) {
          const badges = await page.$$eval("[data-dns-health]", (e) =>
            e.map((b) => [b.getAttribute("data-dns-health"), b.innerText.replace(/\s+/g, " ")]),
          )
          verdict(
            `live/${kind} ${path}: every badge is a known DNS health with its label`,
            badges.every(([h, t]) => live.HEALTHS.includes(h) && t === live.LABELS[h]),
            badges.map((b) => b.join(":")).join(","),
          )
          verdict(
            `live/${kind} ${path}: a badge says ${r.health}, like the Domains list`,
            badges.some(([h]) => h === r.health),
            badges.map((b) => b[0]).join(","),
          )
          const href = await page.locator("a:has([data-dns-health], [data-dns-not-added])").first().getAttribute("href")
          verdict(
            `live/${kind} ${path}: the badge opens the Domains list`,
            href === "/network/domains#domains",
            String(href),
          )
        }
        if (process.env.SHOTS) await page.screenshot({ path: `${process.env.SHOTS}/binding-live-${kind}.png` })
        await page.close()
      }
    }
    await context.close()
  } finally {
    await lbrowser.close()
  }
  console.log(bad ? `${bad} failed` : "all passed")
  process.exit(bad ? 1 : 0)
}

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

const HOST = "shop.example.test"
const OWN_TARGET = "own-0123456789abcdef0123456789abcdef.example.test"
const VALUE = OWN_TARGET
const OWN_REGION = "own-eu-1a2b3c4d.example.test"
const WAITING_NOTE =
  "None of your own nodes can be reached from the internet yet, so the records that send visitors to them are not listed. A new node is checked within a minute; its page under Network shows which ports are closed."
const STRAY = "198.51.100.7"
const rec = (name, type, value, purpose, record_status, observed_values) => ({
  name,
  type,
  value,
  purpose,
  required: purpose !== "apex_routing" && purpose !== "region_routing",
  record_status,
  observed_values,
})
const verification = () =>
  rec(`_acme-challenge.${HOST}`, "CNAME", "token.challenge.example.test", "verification", "verified", [
    "token.challenge.example.test",
  ])
const scenarios = {
  healthy: {
    health: "healthy",
    records: [rec(`*.${HOST}`, "CNAME", VALUE, "routing", "verified", [VALUE])],
  },
  wrong: {
    health: "wrong_address",
    records: [rec(`*.${HOST}`, "CNAME", VALUE, "routing", "wrong_address", [STRAY])],
  },
  missing: {
    health: "missing",
    records: [rec(`*.${HOST}`, "CNAME", VALUE, "routing", "missing", [])],
  },
  own: {
    health: "healthy",
    records: [
      verification(),
      rec(`*.${HOST}`, "CNAME", OWN_TARGET, "routing", "verified", [OWN_TARGET]),
      rec(`eu.${HOST}`, "CNAME", OWN_REGION, "region_routing", "verified", [OWN_REGION]),
    ],
  },
  ownwaiting: {
    health: "healthy",
    routing_note: WAITING_NOTE,
    records: [verification()],
  },
  notadded: { health: "healthy", records: [] },
}
let state = "healthy"
const iso = new Date().toISOString()
const workspaceDomain = () =>
  make("WorkspaceDomain", {
    id: "wsd_000000000001",
    hostname: state === "notadded" ? "other.example.test" : HOST,
    workspace: "personal",
    state: "verified",
    observed_records: [],
    next_check_at: iso,
    last_checked_at: iso,
    purpose: "tunnels",
    certificate: { state: "ready" },
    used_by: [],
    used_by_others: 0,
    created_at: iso,
    records: scenarios[state].records,
    dns_health: scenarios[state].health,
    ...(scenarios[state].routing_note ? { routing_note: scenarios[state].routing_note } : {}),
  })
const binding = { state: "ready", dns: { target: "t.example.test" }, certificate: { state: "ready" } }
const answers = (path) =>
  ({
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
    domains: {
      items: [workspaceDomain()],
      total: 1,
      pagination: { limit: 50, offset: 0, total: 1, next_offset: null },
    },
    announcements: { banner: null, notices: [], unread: 0 },
    "tunnels/tn1": make("Tunnel", { id: "tn1", name: "api tunnel", desired_state: "active" }),
    "tunnels/tn1/routes": {
      items: [
        make("TunnelRoute", {
          id: "rt1",
          tunnel_id: "tn1",
          desired_state: "active",
          priority: 1,
          protocol: "http",
          host_match: { type: "exact", hostname: HOST },
          origin: { scheme: "http", address: "localhost:3000", preserve_host: false },
        }),
      ],
    },
    "tunnels/tn1/domains": {
      items: [make("TunnelDomain", { ...binding, hostname: HOST, id: "dom1", tunnel_id: "tn1", route_id: "rt1" })],
    },
    "tunnels/tunnel_p1": make("Tunnel", {
      id: "tunnel_p1",
      name: "calm-otter-41",
      desired_state: "active",
      stable_endpoint: `https://${HOST}`,
      target: { scheme: "http", address: "localhost:3000" },
      lease: make("TunnelLease", {
        state: "ready",
        endpoint_state: "ready",
        deadline: new Date(Date.now() + 3_600_000).toISOString(),
      }),
      domains: [make("TunnelDomain", { ...binding, hostname: `app.${HOST}`, id: "dom2", tunnel_id: "tunnel_p1" })],
    }),
  })[path]
const api = createServer((request, response) => {
  const path = new URL(request.url, "http://x").pathname.replace(/^\/v1\//, "")
  const data = answers(path)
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
const expected = {
  healthy: ["healthy", "Healthy"],
  wrong: ["wrong_address", "Wrong address"],
  missing: ["missing", "Missing"],
  own: ["healthy", "Healthy"],
  ownwaiting: ["healthy", "Healthy"],
}
const notAdded = "Add to domains"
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
  for (const s of Object.keys(scenarios)) {
    state = s
    for (const [kind, path] of [
      ["lasting", "/tunnels/tn1"],
      ["temporary", "/tunnels/tunnel_p1"],
    ]) {
      const context = await browser.newContext({ viewport: { width: 1280, height: 900 } })
      await context.addCookies([{ name: "pb-dev-session", value: "stub", url: origin }])
      const page = await context.newPage()
      const listed = page.waitForResponse((response) => /\/api\/v1\/domains\b/.test(response.url()), {
        timeout: 120_000,
      })
      listed.catch(() => {})
      await page.goto(`${origin}${path}`, { timeout: 120_000 })
      if (s === "healthy" || s === "own" || s === "ownwaiting") {
        await page
          .getByText(kind === "lasting" ? HOST : `app.${HOST}`, { exact: true })
          .filter({ visible: true })
          .first()
          .waitFor({ timeout: 60_000 })
        await listed
        await page.waitForTimeout(1000)
        check(
          `${s}/${kind}: a working name has no DNS badge`,
          (await page.locator("[data-dns-health], [data-dns-not-added]").count()) === 0,
        )
        if (process.env.SHOTS) await page.screenshot({ path: `${process.env.SHOTS}/binding-${s}-${kind}.png` })
        await context.close()
        continue
      }
      const badge = await page
        .waitForSelector(s === "notadded" ? "[data-dns-not-added]" : "[data-dns-health]", { timeout: 60_000 })
        .catch(() => null)
      check(
        `${s}/${kind}: the domain row shows a DNS badge`,
        Boolean(badge),
        badge
          ? ""
          : squash(
              (
                await page
                  .locator("main")
                  .innerText()
                  .catch(() => "")
              ).slice(0, 300),
            ),
      )
      if (badge) {
        if (s === "notadded") {
          check(`${s}/${kind}: it offers to add the domain`, squash(await badge.innerText()) === notAdded)
        } else {
          const [health, label] = [await badge.getAttribute("data-dns-health"), squash(await badge.innerText())]
          check(
            `${s}/${kind}: it says ${expected[s][1]}, like the Domains list${kind === "temporary" ? " (the name sits under the listed domain)" : ""}`,
            health === expected[s][0] && label === expected[s][1],
            `${health} ${label}`,
          )
        }
        const href = await page.locator("a:has([data-dns-health], [data-dns-not-added])").first().getAttribute("href")
        check(`${s}/${kind}: the badge opens the Domains list`, href === "/network/domains#domains", String(href))
      }
      if (process.env.SHOTS) await page.screenshot({ path: `${process.env.SHOTS}/binding-${s}-${kind}.png` })
      await context.close()
    }
    if (s === "notadded") continue
    const context = await browser.newContext({ viewport: { width: 1280, height: 900 } })
    await context.addCookies([{ name: "pb-dev-session", value: "stub", url: origin }])
    const page = await context.newPage()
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
    await page.getByRole("button", { name: HOST, exact: true }).click({ timeout: 60_000 })
    const panel = await page.waitForSelector('[data-slot="sheet-content"]', { timeout: 60_000 })
    const header = await panel.$eval("[data-dns-health]", (e) => e.getAttribute("data-dns-health"))
    check(`${s}/domains list: the entry says ${expected[s][1]}`, header === expected[s][0], header)
    if (s === "own") {
      const types = await panel.$$eval("[data-dns-record] dt + dd", (els) => els.map((e) => e.innerText.trim()))
      check(`${s}/domains list: has no A or AAAA record`, !types.includes("A") && !types.includes("AAAA"), types.join())
      const routingText = squash(await panel.$eval("[data-dns-record=routing]", (e) => e.innerText))
      check(
        `${s}/domains list: points at own name`,
        routingText.includes("CNAME") && routingText.includes(OWN_TARGET),
        routingText,
      )
    }
    if (s === "ownwaiting") {
      const shownNote = await panel
        .$eval("[data-dns-routing-note]", (e) => e.innerText.replace(/\s+/g, " "))
        .catch(() => "")
      check(`${s}/domains list: shows the routing note`, shownNote === WAITING_NOTE, shownNote)
    }
    await context.close()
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
