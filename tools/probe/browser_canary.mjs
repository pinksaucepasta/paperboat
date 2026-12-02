// The browser half of the browser canary (browser_canary.py): what a person's browser sees. curl never meets the Free plan
// sign-in gate (it acts on page loads only), so links are opened in real Chromium and WebKit here.
// Runs in the Playwright image; one JSON job on stdin, one JSON line per result on stdout. Never prints or logs a cookie,
// token, password or email: URLs lose their query and fragment, page text is scrubbed.
//   {"action":"session", console, state, emailFile, passwordFile, signIn}   keep the console session usable (sign in only when
//                                                                          it is gone and signIn allows it)
//   {"action":"visit", console, state, shots, timeoutMs, visits:[{id,url,who:"out"|"owner",engine,marker}]}
//   {"action":"api", console, state, paths:["/v1/..."]}
import { chmodSync, existsSync, readFileSync, renameSync, writeFileSync } from "node:fs"
import net from "node:net"

const pw = await import(process.env.PW_MODULE ?? "/pw/node_modules/playwright-core/index.mjs")
const job = JSON.parse(readFileSync(0, "utf8"))
const consoleHost = new URL(job.console).hostname
// job.hosts {name: address} pins link hosts to one edge when no container does it (BROWSER_CANARY_LOCAL): Chromium by
// resolver rule; WebKit through a local SOCKS5 mapper (its resolver offered no reliable pin: nss_wrapper was applied on some
// connections only), whose dials are what the visit reports as the address reached, because serverAddr() then names the proxy.
function pinProxy(pins) {
  const to = new Map(pins), reached = new Map()
  const reply = (code) => Buffer.from([5, code, 0, 1, 0, 0, 0, 0, 0, 0])
  const server = net.createServer((client) => {
    client.on("error", () => client.destroy())
    client.once("data", () => {
      client.write(Buffer.from([5, 0]))
      client.once("data", (req) => {
        if (req[1] !== 1 || ![1, 3].includes(req[3])) return client.end(reply(8))
        const named = req[3] === 3
        const host = named ? req.toString("utf8", 5, 5 + req[4]) : [...req.subarray(4, 8)].join(".")
        const ip = to.get(host) ?? host
        const upstream = net.connect(req.readUInt16BE(named ? 5 + req[4] : 8), ip, () => {
          reached.set(host, ip)
          client.write(reply(0))
          client.pipe(upstream)
          upstream.pipe(client)
        })
        upstream.on("error", () => client.destroy())
        client.on("close", () => upstream.destroy())
      })
    })
  })
  return new Promise((resolve) => server.listen(0, "127.0.0.1", () => resolve({ port: server.address().port, reached })))
}
async function launch(engine) {
  const pins = Object.entries(job.hosts ?? {})
  if (!pins.length) return pw[engine].launch()
  if (engine === "chromium")
    return pw.chromium.launch({ args: ["--host-resolver-rules=" + pins.map(([host, ip]) => `MAP ${host} ${ip}`).join(",")] })
  const proxy = await pinProxy(pins)
  const browser = await pw[engine].launch({ proxy: { server: `socks5://127.0.0.1:${proxy.port}` } })
  browser.reached = proxy.reached
  return browser
}
const emit = (line) => process.stdout.write(JSON.stringify(line) + "\n")

const clean = (url) => {
  try {
    const u = new URL(url)
    return u.origin + u.pathname + (u.search || u.hash ? "?…" : "")
  } catch {
    return "(unreadable url)"
  }
}
const scrub = (text, limit = 300) =>
  String(text)
    .replace(/\s+/g, " ")
    .replace(/[^\s@/]+@[^\s@/]+/g, "<email>")
    .replace(/https?:\/\/[^\s"')]+/g, (url) => clean(url))
    .replace(/(?<!support_)\b[A-Za-z0-9_-]{32,}\b/g, "<token>")
    .slice(0, limit)
const firstLine = (error) => scrub(String(error?.message ?? error).split("\n")[0], 200)

// Only the console's own session and the identity provider's cookies are kept between runs. A link host's sign-in cookie
// (__Host-pb-edge) must never be: the next owner visit has to meet the gate again.
const kept = (cookie) => {
  const domain = cookie.domain.replace(/^\./, "")
  return domain === consoleHost || /(^|\.)(authkit\.app|workos\.com)$/.test(domain)
}
async function saveState(context) {
  const state = await context.storageState()
  const out = { cookies: state.cookies.filter(kept), origins: state.origins.filter((o) => o.origin === new URL(job.console).origin) }
  writeFileSync(job.state + ".tmp", JSON.stringify(out), { mode: 0o600 })
  chmodSync(job.state + ".tmp", 0o600)
  renameSync(job.state + ".tmp", job.state)
}
const stored = () => (existsSync(job.state) ? { storageState: job.state } : {})
const me = async (context) => (await context.request.get(job.console + "/api/v1/me", { timeout: 20000 })).status()

async function session() {
  const browser = await pw.chromium.launch()
  try {
    const context = await browser.newContext(stored())
    const page = await context.newPage()
    await page.goto(job.console + "/", { timeout: 30000 }).catch(() => {})
    await page.waitForTimeout(2000)
    if ((await me(context)) === 200) {
      await saveState(context)
      return emit({ session: "ok" })
    }
    if (!job.signIn) return emit({ session: "failed", attempted: false, error: "the stored console session is gone and the next sign-in is not due yet" })
    // Said before anything is typed: a container killed mid sign-in still counts against the sign-in limit.
    emit({ attempted: true })
    try {
      const email = page.locator('input[name="email"]')
      if (!(await email.count())) {
        const link = page.getByRole("link", { name: /sign in/i })
        if (await link.count()) await link.first().click()
      }
      await email.waitFor({ timeout: 30000 })
      await email.fill(readFileSync(job.emailFile, "utf8").trim())
      await page.keyboard.press("Enter")
      await page.waitForSelector('input[type="password"]', { timeout: 30000 })
      await page.fill('input[type="password"]', readFileSync(job.passwordFile, "utf8").trim())
      await page.keyboard.press("Enter")
      await page.waitForURL((url) => url.hostname === consoleHost && !url.pathname.startsWith("/auth/"), { timeout: 45000 })
      await page.waitForTimeout(3000)
      const status = await me(context)
      if (status !== 200) throw new Error("GET /api/v1/me answered " + status + " after the sign-in")
      await saveState(context)
      emit({ session: "signed_in", attempted: true })
    } catch (error) {
      const text = await page.locator("body").innerText({ timeout: 2000 }).catch(() => "")
      // Playwright's call log can quote what was typed: only the first line of the error is kept.
      emit({ session: "failed", attempted: true, error: scrub(`${firstLine(error)} at ${clean(page.url())}: ${text}`, 300) })
    }
  } finally {
    await browser.close()
  }
}

const signInHosts = /(^|\.)(authkit\.app|workos\.com)$/

async function look(page, linkHost, marker, hops) {
  const url = new URL(page.url())
  const title = await page.title()
  const text = (await page.locator("body").innerText({ timeout: 1500 })).trim()
  const doc = [...hops].reverse().find((hop) => hop.status)
  if (url.hostname === linkHost && new RegExp(`^(?:${marker})$`).test(text) && doc?.status < 400) return { final: "content", title, text }
  // The edge's error page (errorpage.go) and the console's both say so in the title or carry a support reference.
  if (/ - Paperboat$/.test(title) && /Reference|Error \d{3}/.test(text)) return { final: "paperboat_error", title, text }
  if (doc?.status >= 400 && url.hostname !== consoleHost) return { final: doc.reference ? "paperboat_error" : "http_error", title, text }
  const emailInput = page.locator('input[type="email"], input[name="email"]').first()
  if ((signInHosts.test(url.hostname) || url.hostname === consoleHost) && (await emailInput.isVisible().catch(() => false)))
    return { final: "signin", title, text }
  return { final: "", title, text }
}

async function visit(browser, v) {
  const context = await browser.newContext(v.who === "owner" ? stored() : {})
  const page = await context.newPage()
  const linkHost = new URL(v.url).hostname
  const hops = []
  const pending = []
  page.on("response", (response) => {
    const request = response.request()
    if (!request.isNavigationRequest() || request.frame() !== page.mainFrame()) return
    const hop = { status: response.status(), method: request.method(), url: clean(response.url()) }
    const reference = response.headers()["x-paperboat-reference"]
    if (reference) hop.reference = reference
    hops.push(hop)
    pending.push(
      (browser.reached
        ? Promise.resolve({ ipAddress: browser.reached.get(new URL(response.url()).hostname) })
        : response.serverAddr()
      )
        .then((address) => address?.ipAddress && (hop.ip = address.ipAddress))
        .catch(() => {}),
    )
  })
  page.on("requestfailed", (request) => {
    if (request.isNavigationRequest() && request.frame() === page.mainFrame())
      hops.push({ failed: scrub(request.failure()?.errorText ?? "failed", 120), url: clean(request.url()) })
  })
  const start = Date.now()
  const deadline = start + (job.timeoutMs ?? 40000)
  let seen = { final: "", title: "", text: "" }
  let gotoError = ""
  try {
    await page.goto(v.url, { timeout: job.timeoutMs ?? 40000, waitUntil: "commit" }).catch((error) => (gotoError = firstLine(error)))
    let previous = ""
    while (Date.now() < deadline) {
      await page.waitForTimeout(700)
      const now = await look(page, linkHost, v.marker, hops).catch(() => null) // mid-navigation: look again
      if (!now) continue
      seen = now
      // Two looks in a row must agree: an error or sign-in page that the app then leaves is not where the visitor ends.
      if (now.final && now.final === previous) break
      previous = now.final
      if (gotoError && !hops.some((hop) => hop.status)) break // the first request never got an answer
    }
    await Promise.race([Promise.all(pending), page.waitForTimeout(2000)])
    const doc = [...hops].reverse().find((hop) => hop.status)
    let final = seen.final
    if (!final) final = doc ? "stuck" : "unreachable"
    const result = {
      id: v.id,
      final,
      status: doc?.status ?? 0,
      url: page.url() === "about:blank" ? clean(v.url) : clean(page.url()),
      title: scrub(seen.title, 80),
      text: scrub(seen.text),
      reference: [...hops].reverse().find((hop) => hop.reference)?.reference ?? "",
      link_ips: [...new Set(hops.filter((hop) => hop.ip && new URL(hop.url.replace("?…", "")).hostname === linkHost).map((hop) => hop.ip))],
      hops: hops.slice(0, 20),
      ms: Date.now() - start,
    }
    if (gotoError) result.error = gotoError
    // The caller decides pass or fail; it asks for a picture of every visit that is not what it expects.
    if (job.shots && !(v.expect ?? []).includes(final)) {
      const shot = `${job.shots}/${v.id}.png`
      await page
        .screenshot({ path: shot, timeout: 5000 })
        .then(() => {
          chmodSync(shot, 0o600)
          result.screenshot = `${v.id}.png`
        })
        .catch((error) => (result.screenshot_error = firstLine(error)))
    }
    // The console session rotates its cookies as it is used: keep what the owner's browser now holds.
    if (v.who === "owner" && (await me(context).catch(() => 0)) === 200) await saveState(context)
    return result
  } finally {
    await context.close()
  }
}

async function visits() {
  const browsers = {}
  try {
    for (const v of job.visits) {
      try {
        browsers[v.engine] ??= await launch(v.engine)
        emit(await visit(browsers[v.engine], v))
      } catch (error) {
        emit({ id: v.id, final: "browser_error", status: 0, hops: [], link_ips: [], error: firstLine(error) })
      }
    }
  } finally {
    for (const browser of Object.values(browsers)) await browser.close().catch(() => {})
  }
}

async function api() {
  const browser = await pw.chromium.launch()
  try {
    const context = await browser.newContext(stored())
    for (const path of job.paths) {
      try {
        const reply = await context.request.get(job.console + "/api" + path, {
          headers: { origin: job.console, "x-paperboat-workspace": "personal" },
          timeout: 20000,
        })
        const text = await reply.text()
        let body = null
        try {
          body = JSON.parse(text)
        } catch {}
        emit({ path, status: reply.status(), body })
      } catch (error) {
        emit({ path, status: 0, error: firstLine(error) })
      }
    }
    if ((await me(context).catch(() => 0)) === 200) await saveState(context)
  } finally {
    await browser.close()
  }
}

await { session, visit: visits, api }[job.action]()
process.exit(0) // the pin mapper's listening socket would keep this process alive
