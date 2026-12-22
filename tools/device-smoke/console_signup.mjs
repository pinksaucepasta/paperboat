// The disposable inbox and the AuthKit sign-up form, shared by fresh_account.mjs and console_invite_mail.mjs.
// The inbox is our own Mailpit when E2E_MAIL_URL is set (E2E_MAIL_USER/E2E_MAIL_PASSWORD: HTTP basic auth;
// E2E_MAIL_DOMAIN, else the URL's host, is the address domain; any address there lands in it) or the smoke settings name
// it (SMOKE_MAIL_URL, and SMOKE_MAIL_CRED: a mode-600 file with user= and password= lines), else mail.tm.
// Nothing secret is printed. A message is {id, text, subject, html, createdAt}; an inbox is identified by its `mailToken`
// (mail.tm: a bearer token; Mailpit: the address itself, so a stored identity keeps its shape).

import { readFileSync } from "node:fs"
import { homedir } from "node:os"

const pause = (ms) => new Promise((resolve) => setTimeout(resolve, ms))

// Both services are third parties to a run: 429 (several runs share an address), 5xx and network errors are retried, at
// most 5 tries (4 waits of Retry-After, else 2^n s, capped 30 s, plus up to 1 s jitter: about 35 s without Retry-After).
// `sleep` is for tests.
async function request(what, url, init, sleep) {
  for (let attempt = 1; ; attempt++) {
    let r, failure
    try {
      r = await fetch(url, init)
      if (r.ok) return r.status === 204 ? null : r.json()
      failure = `HTTP ${r.status}`
      if (r.status !== 429 && r.status < 500) throw new Error(`${what}: ${failure}`)
    } catch (error) {
      if (r && r.status !== 429 && r.status < 500) throw error // a refusal that retrying cannot change
      failure = failure ?? error.message
    }
    if (attempt >= 5) throw new Error(`${what}: ${failure}`)
    const asked = Number(r?.headers.get("retry-after"))
    await sleep(Math.min(30, asked || 2 ** attempt) * 1000 + Math.random() * 1000)
  }
}

export const mailtm = (path, token, body, sleep = pause) =>
  request(`mail.tm ${path.replace(/\/messages\/.*/, "/messages/<id>")}`, "https://api.mail.tm" + path, {
    method: body ? "POST" : "GET",
    headers: { "content-type": "application/json", ...(token ? { authorization: `Bearer ${token}` } : {}) },
    body: body && JSON.stringify(body),
  }, sleep)

// The file's user and password become the environment's, unless that has them.
const loadCredentials = (file) => {
  if (!file) return
  for (const [, key, value] of readFileSync(file.replace(/^~(?=\/)/, homedir()), "utf8").matchAll(/^(user|password)\s*[=:]\s*(.+?)\s*$/gm))
    process.env[`E2E_MAIL_${key.toUpperCase()}`] ||= value
}

const mailUrl = () => process.env.E2E_MAIL_URL || process.env.SMOKE_MAIL_URL

const mailpitConfig = () => {
  const url = mailUrl()
  if (!url) return null
  if (!process.env.E2E_MAIL_URL) loadCredentials(process.env.SMOKE_MAIL_CRED)
  const { E2E_MAIL_USER: user, E2E_MAIL_PASSWORD: password } = process.env
  if (!user || !password) throw new Error("the mail server is set but its login is not: E2E_MAIL_USER / E2E_MAIL_PASSWORD, or the file SMOKE_MAIL_CRED names")
  return { origin: new URL(url).origin, domain: process.env.E2E_MAIL_DOMAIN || new URL(url).hostname, auth: "Basic " + Buffer.from(`${user}:${password}`).toString("base64") }
}

const mailpit = (path, { method = "GET", body } = {}, sleep = pause) => {
  const c = mailpitConfig()
  const what = `mailpit ${method} ${path.split("?")[0].replace(/\/message\/.*/, "/message/<id>")}`
  return request(what, c.origin + path, { method, headers: { authorization: c.auth, "content-type": "application/json" }, body: body && JSON.stringify(body) }, sleep)
}

const mailtmInbox = {
  every: 4000,
  async create(prefix, random) {
    const domain = (await mailtm("/domains"))["hydra:member"][0].domain
    const email = `${prefix}-${random(5).toString("hex")}@${domain}`
    const password = random(12).toString("hex") + "Aa1!"
    await mailtm("/accounts", null, { address: email, password })
    return { email, password, mailToken: (await mailtm("/token", null, { address: email, password })).token }
  },
  async list(token) {
    return ((await mailtm("/messages", token))["hydra:member"] ?? []).map((m) => ({ id: m.id, createdAt: m.createdAt }))
  },
  read: (token, id) => mailtm(`/messages/${id}`, token),
  drop: async () => {},
}

const mailpitInbox = {
  every: 2000,
  async create(prefix, random) {
    const email = `${prefix}-${random(5).toString("hex")}@${mailpitConfig().domain}` // no account to create
    return { email, password: random(12).toString("hex") + "Aa1!", mailToken: email }
  },
  async list(address) {
    const found = await mailpit(`/api/v1/search?query=${encodeURIComponent(`to:${address}`)}`)
    return (found.messages ?? []).map((m) => ({ id: m.ID, createdAt: m.Created }))
  },
  async read(address, id) {
    const m = await mailpit(`/api/v1/message/${encodeURIComponent(id)}`)
    return { id: m.ID, text: m.Text, subject: m.Subject, html: m.HTML, createdAt: m.Created }
  },
  // retention is bounded server side: a failed delete must not fail a sign-up
  drop: (address, id) => mailpit("/api/v1/messages", { method: "DELETE", body: { IDs: [id] } }).catch(() => {}),
}

const inbox = () => (mailUrl() ? mailpitInbox : mailtmInbox)

/** A new inbox: {email, password (for the console account), mailToken}. The caller keeps it in a mode-600 file. */
export const newInbox = (prefix, random) => inbox().create(prefix, random)
/** The messages of an inbox: [{id, createdAt}]. */
export const listMessages = (mailToken) => inbox().list(mailToken)
/** One message in full: {id, text, subject, html, createdAt}. */
export const readMessage = (mailToken, id) => inbox().read(mailToken, id)

/** The first message not in `seen` that `wanted` accepts (called with the full message), within `ms`; it is added to
 * `seen` and, in Mailpit, deleted. */
export async function waitMessage(mailToken, seen, wanted, ms = 180000) {
  const end = Date.now() + ms
  while (Date.now() < end) {
    for (const summary of await listMessages(mailToken)) {
      if (seen.has(summary.id)) continue
      const message = await readMessage(mailToken, summary.id)
      if (!wanted(message)) continue
      seen.add(summary.id)
      await inbox().drop(mailToken, summary.id)
      return message
    }
    await pause(inbox().every)
  }
  return null
}

const sixDigits = (message) => (message.text ?? "").match(/\b(\d{6})\b/)?.[1]

/** From an AuthKit sign-in page: "Sign up", the form, and the emailed code. The caller waits for the redirect back. */
export async function signUpForm(page, { email, password, mailToken }, seen = new Set()) {
  await page.getByRole("link", { name: "Sign up" }).click()
  await page.waitForTimeout(3000)
  for (const [selector, value] of [['input[name="email"]', email], ['input[name="first_name"]', "Final"], ['input[name="last_name"]', "Recheck"]]) {
    if (await page.locator(selector).count()) await page.fill(selector, value)
  }
  await page.keyboard.press("Enter")
  await page.waitForTimeout(4000)
  if (await page.locator('input[type="password"]').count()) {
    await page.fill('input[type="password"]', password)
    await page.keyboard.press("Enter")
    await page.waitForTimeout(5000)
  }
  const mail = await waitMessage(mailToken, seen, sixDigits, 150000)
  if (!mail) throw new Error("no verification code arrived in the disposable inbox")
  const code = sixDigits(mail)
  const boxes = page.locator('input[inputmode="numeric"], input[name="code"], input[autocomplete="one-time-code"]')
  if ((await boxes.count()) > 1) (await boxes.first().click(), await page.keyboard.type(code))
  else await boxes.first().fill(code)
  await page.keyboard.press("Enter").catch(() => {})
  await skipPasskey(page)
}

/** AuthKit may offer passkey enrollment after the code (seen 2026-12-01, G-42 2026-12-03 sat on it for 420 s): skip it, so the caller's wait for the console ends. */
export async function skipPasskey(page) {
  await page.waitForURL(/passkey\/enroll/, { timeout: 30000 }).catch(() => {})
  if (/passkey\/enroll/.test(page.url())) await page.getByText(/skip for now/i).first().click({ timeout: 15000 })
}
