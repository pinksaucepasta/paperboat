// The browser half of the browser canary (browser_canary.py): what a person's browser sees. curl never meets the Free plan
// sign-in gate (it acts on page loads only), so links are opened in real Chromium and WebKit here.
// Runs in the Playwright image; one JSON job on stdin, one JSON line per result on stdout. Never prints or logs a cookie,
// token, password or email: URLs lose their query and fragment, page text is scrubbed.
//   {"action":"session", console, state, emailFile, passwordFile, signIn}   keep the console session usable (sign in only when
//                                                                          it is gone and signIn allows it)
//   {"action":"visit", console, state, shots, timeoutMs, visits:[{id,url,who:"out"|"owner",engine,marker}]}
//   {"action":"api", console, state, paths:["/v1/..."]}
import { chmodSync, existsSync, readFileSync, renameSync, writeFileSync } from "node:fs"

const pw = await import(process.env.PW_MODULE ?? "/pw/node_modules/playwright-core/index.mjs")
const job = JSON.parse(readFileSync(0, "utf8"))
const consoleHost = new URL(job.console).hostname
// job.hosts {name: address} pins link hosts to one edge when no container does it (BROWSER_CANARY_LOCAL): by Chromium's resolver rule.
// Playwright's serverAddr() still reports the address reached. Headless Chromium here is Playwright's chromium-headless-shell.
async function launch(engine) {
  const pins = Object.entries(job.hosts ?? {})
  if (!pins.length) return pw[engine].launch()
  return pw[engine].launch({ args: ["--host-resolver-rules=" + pins.map(([host, ip]) => `MAP ${host} ${ip}`).join(",")] })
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

// Playwright's own calls (page.title(), locator.innerText) can wait on a navigation for as long as it lasts, and they read the
// title, the url and the text at different moments: at a commit they gave "Loading <callback url>" beside the new page's text
// (reproduced 8 of 8 times with a slow callback), which judged a good page as stuck. One evaluate reads all three from one
// document, and a read that does not answer in time throws, so the look is skipped instead of hanging the visit.
const READ_MS = 1500
const within = (promise, what) => {
  let timer
  const late = new Promise((_, reject) => (timer = setTimeout(() => reject(new Error(`${what} did not answer in ${READ_MS} ms`)), READ_MS)))
  return Promise.race([promise, late]).finally(() => clearTimeout(timer))
}

async function look(page, linkHost, marker, hops) {
  const [href, title, body] = await within(
    page.evaluate(() => [location.href, document.title, document.body?.innerText ?? ""]),
    "reading the page",
  )
  const url = new URL(href)
  const text = body.trim()
  const doc = [...hops].reverse().find((hop) => hop.status)
  if (url.hostname === linkHost && new RegExp(`^(?:${marker})$`).test(text) && doc?.status < 400) return { final: "content", title, text }
  // The edge's error page (errorpage.go) and the console's both say so in the title or carry a support reference.
  if (/ - Paperboat$/.test(title) && /Reference|Error \d{3}/.test(text)) return { final: "paperboat_error", title, text }
  if (doc?.status >= 400 && url.hostname !== consoleHost) return { final: doc.reference ? "paperboat_error" : "http_error", title, text }
  const emailInput = page.locator('input[type="email"], input[name="email"]').first()
  if ((signInHosts.test(url.hostname) || url.hostname === consoleHost) && (await within(emailInput.isVisible(), "the sign-in field").catch(() => false)))
    return { final: "signin", title, text }
  return { final: "", title, text }
}

// What the page did while it was visited: every request with its timings, the ones still unanswered, and what the page said.
// Only paths and counts are kept (clean() drops queries and fragments), never a header, cookie or body.
const SLOW_MS = 15000
function watchPage(page, start) {
  const requests = new Map()
  const notes = []
  const at = () => Date.now() - start
  const note = (text) => notes.length < 10 && notes.push(`+${at()}ms ${scrub(text, 160)}`)
  page.on("request", (request) => requests.set(request, { url: clean(request.url()), type: request.resourceType(), from: at() }))
  page.on("response", (response) => {
    const entry = requests.get(response.request())
    if (entry) Object.assign(entry, { status: response.status(), answered: at() })
  })
  page.on("requestfinished", (request) => requests.has(request) && (requests.get(request).done = at()))
  page.on("requestfailed", (request) => requests.has(request) && (requests.get(request).failed = scrub(request.failure()?.errorText ?? "failed", 60)))
  page.on("console", (message) => ["error", "warning"].includes(message.type()) && note(`console.${message.type()}: ${message.text()}`))
  page.on("pageerror", (error) => note(`pageerror: ${firstLine(error)}`))
  const line = (e) => `+${e.from}ms ${e.type} ${e.url} ${e.failed ? "failed " + e.failed : (e.status ?? "no answer") + (e.done === undefined ? " unfinished" : "")}` +
    (e.done === undefined ? ` after ${at() - e.from}ms` : ` in ${e.done - e.from}ms`)
  return {
    async trace(page) {
      const all = [...requests.values()]
      const state = await within(page.evaluate(() => [document.readyState, document.body?.innerText.length ?? 0]), "reading the page state").catch((error) => [firstLine(error), 0])
      return {
        ready: state[0],
        body_chars: state[1],
        requests: all.length,
        unfinished: all.filter((e) => e.done === undefined && !e.failed).slice(0, 12).map(line),
        failed: all.filter((e) => e.failed).slice(0, 8).map(line),
        slowest: all.filter((e) => e.done !== undefined).sort((a, b) => b.done - b.from - (a.done - a.from)).slice(0, 6).map(line),
        notes,
      }
    },
  }
}

async function visit(browser, v) {
  const context = await browser.newContext(v.who === "owner" ? stored() : {})
  const page = await context.newPage()
  const linkHost = new URL(v.url).hostname
  const hops = []
  const pending = []
  const start = Date.now()
  const watch = watchPage(page, start)
  page.on("response", (response) => {
    const request = response.request()
    if (!request.isNavigationRequest() || request.frame() !== page.mainFrame()) return
    const hop = { status: response.status(), method: request.method(), url: clean(response.url()) }
    const reference = response.headers()["x-paperboat-reference"]
    if (reference) hop.reference = reference
    hops.push(hop)
    pending.push(
      response
        .serverAddr()
        .then((address) => address && (hop.ip = address.ipAddress))
        .catch(() => {}),
    )
  })
  page.on("requestfailed", (request) => {
    if (request.isNavigationRequest() && request.frame() === page.mainFrame())
      hops.push({ failed: scrub(request.failure()?.errorText ?? "failed", 120), url: clean(request.url()) })
  })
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
    // Where the time went, for a visit that is not what the caller expects or took long: the next failure carries its own proof.
    if (!(v.expect ?? []).includes(final) || result.ms > SLOW_MS) result.trace = await watch.trace(page)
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
        emit({ path, status: reply.status(), body, reference: reply.headers()["support-reference"] })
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
