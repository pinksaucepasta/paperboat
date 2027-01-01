// The status page in a real browser, on the real Worker code and a local database filled by tools/demo-seed.mjs: all fine and one region down,
// on a wide screen and on a 360 px phone. Needs the built page (bun run build).
// usage: PW_MODULE=<playwright-core index.mjs> PW_CHROMIUM=<chromium path> node test/check-page.mjs [screenshot dir]
import assert from "node:assert/strict"
import { execFileSync } from "node:child_process"
import { mkdirSync, mkdtempSync, readFileSync, existsSync, statSync } from "node:fs"
import { createServer } from "node:http"
import { tmpdir } from "node:os"
import { extname, join, normalize } from "node:path"
import { fileURLToPath } from "node:url"
import { getPlatformProxy } from "wrangler"
import "./sockets.ts" // Node has no cloudflare:sockets: registered before the Worker's code is loaded

const { handle } = await import("../lib/api.ts")
const { buildSnapshot, evaluate, loadCatalog, saveReport } = await import("../lib/store.ts")
const { chromium } = await import(process.env.PW_MODULE ?? "playwright-core")
const shots = process.argv[2] ?? mkdtempSync(join(tmpdir(), "status-shots-"))
mkdirSync(shots, { recursive: true })
const here = (p) => fileURLToPath(new URL(p, import.meta.url))
const types = { ".html": "text/html", ".js": "text/javascript", ".css": "text/css", ".svg": "image/svg+xml" }

const browser = await chromium.launch(process.env.PW_CHROMIUM ? { executablePath: process.env.PW_CHROMIUM } : {})
try {
  for (const down of [[], ["relay:india"]]) {
    const { env, dispose } = await getPlatformProxy({
      configPath: here("../wrangler.local.jsonc"),
      persist: { path: mkdtempSync(join(tmpdir(), "status-page-")) },
    })
    const run = (sql) => env.DB.prepare(sql).run()
    const statements = (text) => text.split(/;\n/).map((s) => s.trim())
    for (const sql of statements(readFileSync(here("../lib/schema.sql"), "utf8").replace(/\s*--.*$/gm, "")))
      if (sql) await run(sql)
    const seed = execFileSync(process.execPath, ["--import", here("sockets.ts"), here("../tools/demo-seed.mjs")])
    for (const sql of statements(seed.toString())) if (sql) await run(sql)
    await run("DELETE FROM maintenance")
    await run("DELETE FROM reports")
    const cat = await loadCatalog(env.DB),
      now = Date.now()
    const units = cat.components.flatMap((c) => c.units).filter((u) => u.vantage === "cloudflare")
    for (let i = 5; i >= 0; i--) {
      const results = Object.fromEntries(units.map((u) => [u.id, [down.includes(u.id) ? 0 : 1, 100]]))
      await saveReport(env.DB, "cloudflare", now - i * 60_000, now - i * 60_000, true, "check", results)
    }
    await evaluate(env.DB, now, cat)
    await buildSnapshot(env.DB, now, now, cat)

    const server = createServer(async (req, res) => {
      if (req.url.startsWith("/api/")) {
        const answer = await handle(new Request(`http://${req.headers.host}${req.url}`), env, { waitUntil() {} })
        res.writeHead(answer.status, Object.fromEntries(answer.headers))
        return res.end(Buffer.from(await answer.arrayBuffer()))
      }
      let file = join(here("../dist"), normalize(req.url.split("?")[0]))
      if (existsSync(file) && statSync(file).isDirectory()) file = join(file, "index.html")
      if (!existsSync(file)) return res.writeHead(404).end()
      res.writeHead(200, { "content-type": types[extname(file)] ?? "application/octet-stream" })
      res.end(readFileSync(file))
    }).listen(0, "127.0.0.1")
    await new Promise((r) => server.once("listening", r))

    const name = down.length ? "region-down" : "all-fine"
    for (const [size, width] of [
      ["wide", 1100],
      ["360", 360],
    ]) {
      const page = await browser.newPage({ viewport: { width, height: 800 } })
      await page.goto(`http://127.0.0.1:${server.address().port}/`)
      await page.locator(".region").first().waitFor()
      const text = await page.locator("#system").innerText()
      for (const word of ["API and sign-in", "Relays", "Tunnels", "Europe", "India", "US"])
        assert.ok(text.includes(word), `${name}: "${word}" is missing`)
      assert.ok(!/Service ready|Public read|Machines connect/.test(text), `${name}: an inner check is shown`)
      assert.equal(await page.locator(".region").count(), 6)
      assert.equal(await page.locator(".region-impact").count(), down.length)
      assert.ok(
        await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth),
        `${name}: the page scrolls sideways at ${width} px`,
      )
      await page.screenshot({ path: join(shots, `status-${name}-${size}.png`), fullPage: true })
      await page.close()
    }
    server.close()
    await dispose()
  }
  console.log("PASS the status page: regions, one down, and no sideways scroll at 360 px")
} finally {
  await browser.close()
}
