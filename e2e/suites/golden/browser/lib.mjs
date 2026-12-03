// Shared by every golden browser driver. Runs on a claimed Linux pool runner, never on the controller.
//
// Input: one JSON object on stdin {origin, args, env, state, out, pw, deadline}. Nothing secret is ever in argv.
// Output: exactly one marker line on stdout:
//   E2E-RESULT <json>   exit 0    the driver finished and every assertion held
//   E2E-FAIL <json>     exit 10   fail()/check(), or any error while driving the product
//   E2E-SETUP <json>    exit 11   the harness itself could not run (no browser, third-party rate limit)
// Any other ending is harness trouble to the caller.
// Screenshots, a HAR and the page console (console.*, uncaught page and worker errors, as `<stamp>-console.ndjson`, scrubbed)
// of every context are always written under `out`; the HAR is sanitised before it exists
// under a name the caller pulls (no cookies, no credential headers, no bodies, no query values).
import { appendFileSync, chmodSync, existsSync, mkdirSync, readFileSync, renameSync, rmSync, writeFileSync } from "node:fs"

export class CheckFailed extends Error {}
export class HarnessError extends Error {}
export const fail = (message) => {
  throw new CheckFailed(message)
}
export const check = (condition, message) => {
  if (!condition) fail(message)
  return condition
}
export const equal = (got, want, what) => check(got === want, `${what}: got ${JSON.stringify(got)}, want ${JSON.stringify(want)}`)

// one line, no addresses, no long token-like strings, no query strings
export const scrub = (text) =>
  String(text ?? "")
    .replace(/\u001b\[[0-9;]*m/g, "")
    .replace(/[^\s@"'<>(]+@[^\s@"'<>)]+\.[a-z]{2,}/gi, "<email>")
    .replace(/(https?:\/\/[^\s"'?#]+)[?#][^\s"']*/gi, "$1?<query>")
    .replace(/\b(?:pbat|pbet|pbrt|pbst|cs_test|whsec|sk_test)_[A-Za-z0-9_-]{8,}/g, "<token>")
    .replace(/\beyJ[A-Za-z0-9_.-]{20,}/g, "<jwt>")

export const writePrivate = (file, text) => {
  const temporary = `${file}.tmp-${process.pid}`
  writeFileSync(temporary, text, { mode: 0o600 })
  chmodSync(temporary, 0o600)
  renameSync(temporary, file)
}

const HIDDEN_HEADERS = /^(cookie|set-cookie|authorization|proxy-authorization|x-.*(token|secret|key|auth|csrf).*|.*-api-key|idempotency-key)$/i
const bareURL = (value) => {
  try {
    const url = new URL(value)
    const query = [...url.searchParams.keys()].map((key) => `${key}=_`).join("&")
    return `${url.protocol}//${url.host}${url.pathname}${query ? "?" + query : ""}`
  } catch {
    return String(value).split(/[?#]/)[0]
  }
}
const cleanHeaders = (headers) =>
  (headers ?? [])
    .filter((h) => !HIDDEN_HEADERS.test(h.name))
    .map((h) => (/^(location|referer|:path|content-location|link|refresh)$/i.test(h.name) ? { name: h.name, value: bareURL(h.value) } : h))

export function sanitiseHar(raw, target) {
  try {
    const har = JSON.parse(readFileSync(raw, "utf8"))
    for (const page of har.log.pages ?? []) page.title = bareURL(page.title)
    for (const entry of har.log.entries ?? []) {
      const { request, response } = entry
      request.url = bareURL(request.url)
      request.headers = cleanHeaders(request.headers)
      request.cookies = []
      request.queryString = []
      delete request.postData
      response.headers = cleanHeaders(response.headers)
      response.cookies = []
      if (response.redirectURL) response.redirectURL = bareURL(response.redirectURL)
      if (response.content) delete response.content.text
      delete entry._webSocketMessages
    }
    writePrivate(target, JSON.stringify(har))
  } catch {
    // an unreadable HAR is dropped: the raw one is never kept
  } finally {
    rmSync(raw, { force: true })
  }
}

async function readInput() {
  const chunks = []
  for await (const chunk of process.stdin) chunks.push(chunk)
  return JSON.parse(Buffer.concat(chunks).toString("utf8"))
}

class Harness {
  constructor(input, playwright) {
    Object.assign(this, { input, playwright, args: input.args ?? {}, env: input.env ?? {}, origin: input.origin, out: input.out })
    this.engine = this.env.E2E_ENGINE || "chromium"
    for (const [key, value] of Object.entries(this.env)) if (key.startsWith("E2E_MAIL_")) process.env[key] = value // the inbox (console_signup.mjs) reads these
    this.browsers = new Map()
    this.contexts = []
    this.serverErrors = [] // every response >= 500 any page of this run received
    this.pageErrors = [] // uncaught exceptions in the page
    this.consoleErrors = [] // console.error/warning and uncaught page or worker errors, for the failure message
    this.consoleLines = 0
    this.stage = "start" // the part of the driver that was running, added to a failure
  }

  step(name) {
    this.stage = name
    console.error(`step: ${scrub(name)}`)
  }

  async browser(engine = this.engine) {
    if (!this.browsers.has(engine)) {
      try {
        this.browsers.set(engine, await this.playwright[engine].launch({ headless: true }))
      } catch (error) {
        throw new HarnessError(`the ${engine} browser did not launch on this runner: ${scrub(error.message).slice(0, 300)}`)
      }
    }
    return this.browsers.get(engine)
  }

  /** A new browser context. state: a storage state file to start from (and to save to when save is true). */
  async context({ state, save = false, engine = this.engine, label, ...options } = {}) {
    const browser = await this.browser(engine)
    const name = `${this.contexts.length + 1}-${engine}${label ? "-" + label : ""}`
    const raw = `${this.out}/${this.stamp}-${name}.har.raw`
    const context = await browser.newContext({
      viewport: { width: 1280, height: 800 },
      recordHar: { path: raw, content: "omit" },
      ...(state && existsSync(state) ? { storageState: state } : {}),
      ...options,
    })
    context.setDefaultTimeout(30000)
    context.setDefaultNavigationTimeout(90000)
    context.on("response", (response) => {
      if (response.status() < 500) return
      this.serverErrors.push({ status: response.status(), method: response.request().method(), url: bareURL(response.url()), reference: response.headers()["x-paperboat-reference"] ?? "" })
    })
    context.on("page", (page) => page.on("pageerror", (error) => this.pageErrors.push({ url: bareURL(page.url()), error: scrub(error.message).slice(0, 300) })))
    context.on("console", (message) => this.console(name, message.type(), message.text(), message.location()?.url))
    context.on("weberror", (webError) => this.console(name, "pageerror", webError.error()?.message, webError.page()?.url()))
    this.contexts.push({ context, name, raw, state: save ? state : null })
    return context
  }

  /** The session's own page: its context starts from the session state and saves it back when the driver ends. */
  async page(options = {}) {
    if (!this.main) this.main = await this.context({ state: this.input.state, save: true, ...options })
    return this.main.newPage()
  }

  /** One console line of a context into `<stamp>-console.ndjson` (bounded: 5000 lines of 1000 characters). */
  console(context, type, text, url) {
    if (this.consoleLines >= 5000) return
    this.consoleLines++
    const line = { at: new Date().toISOString(), context, type, text: scrub(text).slice(0, 1000), url: bareURL(url ?? "") }
    if (type === "error" || type === "warning" || type === "pageerror") this.consoleErrors.push(line)
    appendFileSync(`${this.out}/${this.stamp}-console.ndjson`, JSON.stringify(line) + "\n", { mode: 0o600 })
  }

  async shot(page, name) {
    await page.screenshot({ path: `${this.out}/${this.stamp}-${name}.png`, fullPage: false, timeout: 10000 }).catch(() => {})
  }

  /** No response of this run was a 5xx. */
  noServerErrors(what) {
    check(this.serverErrors.length === 0, `${what}: server errors ${this.serverErrors.map((e) => `${e.status} ${e.method} ${e.url} ${e.reference}`).slice(0, 5).join("; ")}`)
  }

  async close() {
    let index = 0
    for (const entry of this.contexts) {
      for (const page of entry.context.pages()) await this.shot(page, `final-${entry.name}-${++index}`)
      if (entry.state) {
        const state = await entry.context.storageState().catch(() => null)
        if (state) writePrivate(entry.state, JSON.stringify(state))
      }
      await entry.context.close().catch(() => {})
      if (existsSync(entry.raw)) sanitiseHar(entry.raw, entry.raw.replace(/\.raw$/, ""))
    }
    for (const browser of this.browsers.values()) await browser.close().catch(() => {})
  }
}

/** Where a page is, without its query. */
export const where = (page) => {
  try {
    const url = new URL(page.url())
    return `${url.host}${url.pathname}`
  } catch {
    return page.url().split("?")[0]
  }
}

/** The visible text of a page in one bounded line, for failure messages. */
export const textOf = async (page, limit = 300) => {
  const text = await page.locator("body").innerText({ timeout: 3000 }).catch(() => "(no text)")
  return scrub(text.replace(/\s+/g, " ")).slice(0, limit)
}

/** Notes the first phase outside `normal`, when and with what text, so a failure says when it went wrong and
 * not only when the wait gave up. note(phase) returns the phase; seen() is "" or "; first <phase> at <time>: <text>". */
export function firstOff(page, normal) {
  let first = ""
  return {
    note: async (phase) => {
      if (!first && phase && !normal.includes(phase)) first = `; first ${phase} at ${new Date().toISOString()}: ${await textOf(page)}`
      return phase
    },
    seen: () => first,
  }
}

/** Wait for the locator to be visible; a timeout is a failed assertion naming what the page showed instead. */
export async function see(page, locator, what, timeout = 30000) {
  try {
    await locator.first().waitFor({ state: "visible", timeout })
  } catch {
    fail(`${what}: not visible within ${timeout / 1000}s at ${where(page)}; the page shows: ${await textOf(page)}`)
  }
  return locator.first()
}

/** Poll probe() until it is truthy. */
export async function until(probe, timeout, what, interval = 500) {
  const end = Date.now() + timeout
  let last
  for (;;) {
    try {
      const value = await probe()
      if (value) return value
      last = value
    } catch (error) {
      if (error instanceof HarnessError) throw error
      last = error.message
    }
    if (Date.now() >= end) fail(`not within ${timeout / 1000}s: ${what}; last: ${scrub(JSON.stringify(last ?? null)).slice(0, 300)}`)
    await new Promise((resolve) => setTimeout(resolve, interval))
  }
}

export async function drive(body) {
  let harness
  let finished = false
  const end = async (marker, code, value) => {
    if (finished) return
    finished = true
    await Promise.race([harness?.close(), new Promise((resolve) => setTimeout(resolve, 20000))]).catch(() => {})
    process.stdout.write(`${marker} ${JSON.stringify(value)}\n`, () => process.exit(code))
  }
  const failed = (error) => {
    const setup = error instanceof HarnessError
    const message = scrub(error?.message ?? error).slice(0, 1500)
    return end(setup ? "E2E-SETUP" : "E2E-FAIL", setup ? 11 : 10, {
      message: `[${harness?.stage ?? "start"}] ${message}`,
      serverErrors: harness?.serverErrors.slice(0, 10) ?? [],
      pageErrors: harness?.pageErrors.slice(0, 10) ?? [],
      consoleErrors: (harness?.consoleErrors ?? []).slice(-10).map(({ type, text, url }) => ({ type, text: text.slice(0, 200), url })),
    })
  }
  try {
    const input = await readInput()
    mkdirSync(input.out, { recursive: true, mode: 0o700 })
    let playwright
    try {
      playwright = await import(input.pw)
    } catch (error) {
      throw new HarnessError(`playwright did not load: ${error.message}`)
    }
    harness = new Harness(input, playwright.default ?? playwright)
    harness.stamp = new Date().toISOString().slice(11, 19).replace(/:/g, "")
    // the driver ends before the controller's own deadline, so a hang still leaves screenshots and a HAR
    if (input.deadline) setTimeout(() => failed(new CheckFailed(`the browser step did not finish within ${input.deadline}s`)), input.deadline * 1000).unref()
    const value = await body(harness)
    await end("E2E-RESULT", 0, value ?? {})
  } catch (error) {
    await failed(error)
  }
}
