// The browser half of tools/dev/dev-check.sh: node dev-check.mjs signin|token|services [full]|reload|changed|again|pages (PW_MODULE: playwright-core).
import { execFileSync } from "node:child_process"
import { randomUUID } from "node:crypto"
import { readFileSync, writeFileSync } from "node:fs"

const { chromium } = await import(process.env.PW_MODULE ?? "playwright-core")
const accounts = JSON.parse(readFileSync(".dev/accounts.json", "utf8"))
const domain = process.env.PAPERBOAT_DEV_DOMAIN
const consoleUrl = domain ? `https://app.${domain}` : "http://app.localhost:3100"
const adminUrl = domain ? `https://admin.${domain}` : "http://admin.localhost:3200"
const spentFile = ".dev/check-spent"
const started = Date.now()
const signInForm = "packages/ui/components/sign-in-form.tsx"

/** The next authenticator code: each works once. */
async function code() {
  const read = () => execFileSync("make", ["-s", "dev-code"], { encoding: "utf8" }).trim()
  let spent = ""
  try {
    spent = readFileSync(spentFile, "utf8")
  } catch {}
  let now = read()
  while (now === spent) {
    await new Promise((done) => setTimeout(done, 1000))
    now = read()
  }
  writeFileSync(spentFile, now)
  return now
}

/** A write as the page's own code makes it. */
async function post(page, path, body) {
  const answer = await page.evaluate(
    async ([path, body, key]) => {
      const headers = { "content-type": "application/json", "idempotency-key": key }
      const response = await fetch(path, { method: "POST", headers, body: JSON.stringify(body) })
      return { status: response.status, text: await response.text() }
    },
    [path, body, randomUUID()],
  )
  if (answer.status >= 300) throw new Error(`POST ${path}: ${answer.status} ${answer.text.slice(0, 200)}`)
  return answer.text ? JSON.parse(answer.text).data : {}
}

async function shows(page, text, timeout = 120_000) {
  await page
    .getByText(text)
    .first()
    .waitFor({ timeout })
    .catch(async () => {
      throw new Error(`${page.url()} does not show "${text}": ${(await page.locator("body").innerText()).slice(0, 400)}`)
    })
  console.error(`${page.url()} shows "${text}"`)
}

/** A code of the same half minute may have been used by make dev itself: then the next one. */
async function withCode(use) {
  for (let left = 2; ; left--) {
    const now = await code()
    try {
      return await use(now)
    } catch (error) {
      if (left === 0) throw error
    }
  }
}

const browser = await chromium.launch({ executablePath: process.env.PW_CHROMIUM })
const open = async (url) => {
  const page = await (await browser.newContext({ viewport: { width: 1280, height: 900 }, ignoreHTTPSErrors: true })).newPage()
  await page.goto(url, { timeout: 180_000 })
  return page
}

async function adminPanel() {
  const admin = await open(adminUrl + "/login")
  await post(admin, "/api/v1/operator/login", { email: accounts.AdminEmail, password: accounts.AdminPassword })
  await withCode((now) => post(admin, "/api/v1/operator/mfa/verify", { code: now }))
  return admin
}

/** Asks every second until good says so of the answer. */
async function until(page, path, good, seconds = 120) {
  let answer
  for (let left = seconds; left > 0; left--) {
    answer = await page.evaluate(async (path) => (await fetch(path)).text(), path)
    if (good(JSON.parse(answer).data)) return console.error(`${path} is as it should be`)
    await new Promise((done) => setTimeout(done, 1000))
  }
  throw new Error(`${path}: ${answer.slice(0, 1500)}`)
}

async function owner() {
  const page = await open(consoleUrl + "/login")
  await post(page, "/api/v1/auth/password/sign-in", { email: accounts.AdminEmail, password: accounts.AdminPassword })
  await withCode((now) => post(page, "/api/v1/auth/second-factor/verify", { code: now }))
  return page
}

const steps = {
  async signin() {
    const page = await owner()
    await page.goto(consoleUrl + "/", { timeout: 180_000 })
    await shows(page, "sample-laptop")
    const member = await open(consoleUrl + "/login")
    await post(member, "/api/v1/auth/password/sign-in", { email: accounts.MemberEmail, password: accounts.MemberPassword })
    const teams = await member.evaluate(async () => (await fetch("/api/v1/teams")).text())
    if (!teams.includes("dev-team")) throw new Error(`the member is not in the team: ${teams.slice(0, 300)}`)
    const admin = await adminPanel()
    await admin.goto(adminUrl + "/regions", { timeout: 180_000 })
    await shows(admin, "Development")
  },
  async token() {
    const { bootstrap_token: token } = await post(await owner(), "/api/v1/machine-enrollments", {})
    if (!token) throw new Error("no token")
    process.stdout.write(token)
  },
  /** The machine with its parts, no problem of storage, tracker or backups, and an error of a page that reaches the tracker. */
  async services() {
    const full = process.argv[3] === "full"
    const admin = await adminPanel()
    const wanted = full ? ["storage", "tracker", "watcher", "server"] : ["watcher", "server"]
    await until(admin, "/api/v1/admin/main-servers", ({ machines }) =>
      machines.some((m) => m.last_report_at && !m.silent && wanted.every((part) => m.parts.includes(part))),
    )
    if (!full) return
    await until(admin, "/api/v1/admin/settings/backups", (plan) => plan.state === "off")
    const page = await open(consoleUrl + "/login")
    await page.evaluate(() => setTimeout(() => { throw new TypeError("dev-check") }, 0))
    await until(admin, "/api/v1/admin/sentry/issues", (list) => JSON.stringify(list).includes("TypeError"))
    await until(admin, "/api/v1/admin/problems", ({ checked_at: at, open }) => {
      const bad = open.filter((p) => /storage|error tracker|backup/i.test(p.title))
      if (bad.length > 0 && Date.now() - Date.parse(at) < 30_000) console.error(`open: ${JSON.stringify(bad)}`)
      return Date.parse(at) > started && bad.length === 0
    }, 240)
    const tracker = await open("https://errors.localhost/login")
    const signedIn = await tracker.evaluate(
      async ([email, password]) => {
        await fetch("/_allauth/browser/v1/config")
        const token = document.cookie.match(/csrftoken=([^;]+)/)?.[1] ?? ""
        const headers = { "content-type": "application/json", "x-csrftoken": token }
        return (await fetch("/_allauth/browser/v1/auth/login", { method: "POST", headers, body: JSON.stringify({ email, password }) })).status
      },
      [accounts.AdminEmail, readFileSync(".dev/tracker-password", "utf8")],
    )
    if (signedIn !== 200) throw new Error(`the sign-in to the error tracker answers ${signedIn}`)
    console.error("the printed password signs in to the error tracker")
  },
  async reload() {
    const page = await open(consoleUrl + "/login")
    await shows(page, "Forgot password?")
    await page.evaluate(() => (window.sameLoad = true))
    const before = readFileSync(signInForm, "utf8")
    writeFileSync(signInForm, before.replace("Forgot password?", "Changed by dev-check"))
    try {
      await shows(page, "Changed by dev-check")
      if (!(await page.evaluate(() => window.sameLoad))) console.error("the page was loaded anew")
    } finally {
      writeFileSync(signInForm, before)
    }
  },
  async changed() {
    await shows(await open(consoleUrl + "/login"), "Changed by dev-check")
  },
  /** The pages of console and admin panel load without an error in the browser. */
  async pages() {
    const errors = []
    const visit = async (page, origin, paths) => {
      page.on("pageerror", (error) => errors.push(`${page.url()}: ${error.message}`))
      page.on("console", (message) => {
        if (message.type() === "error") errors.push(`${page.url()}: ${message.text()} ${message.location().url}`)
      })
      for (const path of paths) {
        const answer = await page.goto(origin + path, { timeout: 180_000 })
        if (!answer.ok()) errors.push(`${origin}${path}: ${answer.status()}`)
        await page.locator("h1, h2, main").first().waitFor({ timeout: 60_000 })
        await new Promise((done) => setTimeout(done, 1500)) // what it loads after
      }
      console.error(`${paths.length} pages of ${origin} were opened`)
    }
    const consolePaths = "/ /terminals /terminals/new /tunnels /files /environment /recipes /network /logs /access /team /usage /config /account"
    const adminPaths = "/overview /users /teams /machines /servers /regions /releases /errors /abuse /announcements /audit /analytics /settings"
    await visit(await owner(), consoleUrl, consolePaths.split(" "))
    await visit(await adminPanel(), adminUrl, adminPaths.split(" "))
    if (errors.length > 0) throw new Error(`errors in the browser:\n${[...new Set(errors)].join("\n").slice(0, 6000)}`)
  },
  async again() {
    const page = await owner()
    await page.goto(consoleUrl + "/", { timeout: 180_000 })
    await shows(page, "sample-laptop")
    if (process.platform === "linux") await shows(page, "box")
  },
}

try {
  await steps[process.argv[2]]()
} catch (error) {
  console.error(`FAIL ${error.message}`)
  process.exitCode = 1
} finally {
  await browser.close()
}
