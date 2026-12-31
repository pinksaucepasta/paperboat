// The browser half of tools/dev-check.sh: node dev-check.mjs signin|token|reload|again (PW_MODULE: playwright-core).
import { execFileSync } from "node:child_process"
import { randomUUID } from "node:crypto"
import { readFileSync, writeFileSync } from "node:fs"

const { chromium } = await import(process.env.PW_MODULE ?? "playwright-core")
const accounts = JSON.parse(readFileSync(".dev/accounts.json", "utf8"))
const consoleUrl = "http://app.localhost:3100"
const adminUrl = "http://admin.localhost:3200"
const spentFile = ".dev/check-spent"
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
  const page = await (await browser.newContext({ viewport: { width: 1280, height: 900 } })).newPage()
  await page.goto(url, { timeout: 180_000 })
  return page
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
    const admin = await open(adminUrl + "/login")
    await post(admin, "/api/v1/operator/login", { email: accounts.AdminEmail, password: accounts.AdminPassword })
    await withCode((now) => post(admin, "/api/v1/operator/mfa/verify", { code: now }))
    await admin.goto(adminUrl + "/regions", { timeout: 180_000 })
    await shows(admin, "Development")
  },
  async token() {
    const { bootstrap_token: token } = await post(await owner(), "/api/v1/machine-enrollments", {})
    if (!token) throw new Error("no token")
    process.stdout.write(token)
  },
  async reload() {
    const before = readFileSync(signInForm, "utf8")
    const after = before.replace("Forgot password?", "Changed by dev-check")
    if (after === before) throw new Error(`${signInForm} has no "Forgot password?": change this step to a text it shows`)
    const page = await open(consoleUrl + "/login")
    await shows(page, "Forgot password?")
    await page.evaluate(() => (window.sameLoad = true))
    writeFileSync(signInForm, after)
    try {
      await shows(page, "Changed by dev-check")
      if (!(await page.evaluate(() => window.sameLoad))) console.error("the page was loaded anew")
    } finally {
      writeFileSync(signInForm, before)
    }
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
