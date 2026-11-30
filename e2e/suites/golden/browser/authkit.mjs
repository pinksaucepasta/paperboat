// The hosted sign-up/sign-in pages and the disposable inbox, for throwaway accounts. The inbox calls and the sign-up
// form are tools/device-smoke/console_signup.mjs, staged beside the drivers. An identity file (mode 0600, on this
// runner only) holds {email, password, mailToken, stage, account_id}. Nothing in it is ever printed except the
// address, which goes to the controller in the result so it can be registered as a secret before anything is logged.
import { randomBytes } from "node:crypto"
import { existsSync, readFileSync } from "node:fs"
import { mailtm, newInbox, waitMessage } from "./console_signup.mjs"
import { CheckFailed, HarnessError, fail, scrub, textOf, until, where, writePrivate } from "./lib.mjs"

export { mailtm, waitMessage }

export const readIdentity = (file) => JSON.parse(readFileSync(file, "utf8"))
export const saveIdentity = (file, identity) => writePrivate(file, JSON.stringify(identity))

/** Health check before a sign-up: the mail service answers for this very inbox. */
async function healthy(identity) {
  try {
    const list = await mailtm("/messages", identity.mailToken)
    if (!Array.isArray(list?.["hydra:member"])) throw new Error("the message list is missing")
  } catch (error) {
    throw new HarnessError(`the disposable mail service failed its health check: ${scrub(error.message)}`)
  }
  return identity
}

/** The disposable-mail service is a third party: its failures are harness trouble, never a product verdict. */
export async function ensureInbox(file) {
  if (existsSync(file)) return healthy(readIdentity(file))
  let identity
  try {
    identity = await newInbox("gp", randomBytes)
  } catch (error) {
    throw new HarnessError(`the disposable mail service refused a new inbox: ${scrub(error.message)}`)
  }
  identity.stage = "inbox"
  saveIdentity(file, identity)
  return healthy(identity)
}

export const onConsole = (origin, url) => url.origin === origin && !url.pathname.startsWith("/auth/")

/** GET /api/v1/me with the page's cookies: {status, data}. */
export async function me(origin, page) {
  const response = await page.request.get(origin + "/api/v1/me", { timeout: 30000, failOnStatusCode: false }).catch((error) => ({ error }))
  if (response.error) return { status: 0, data: null }
  const body = await response.json().catch(() => null)
  return { status: response.status(), data: body?.data ?? null }
}

const throttled = async (page) => {
  const text = await textOf(page, 600)
  return /too many (requests|attempts)|rate limit|try again later|verify you are (a )?human|just a moment/i.test(text) ? text : ""
}

const CODE_INPUTS = 'input[inputmode="numeric"]:visible, input[name="code"]:visible, input[autocomplete="one-time-code"]:visible'

const sixDigits = (message) => (message.text ?? "").match(/\b(\d{6})\b/)?.[1]

/** The hosted sign-up form (as tools/device-smoke/console_signup.mjs drives it) and the emailed code. With `resend`,
 * a code that has not come after 75s (delivered ones take 20-40s; a lost one never comes) is asked for again once,
 * and identity.resent records it. */
async function signUpForm(page, identity, seen, resend) {
  await page.getByRole("link", { name: "Sign up" }).click()
  await page.waitForTimeout(3000)
  for (const [selector, value] of [['input[name="email"]', identity.email], ['input[name="first_name"]', "Golden"], ['input[name="last_name"]', "Path"]]) {
    if (await page.locator(selector).count()) await page.fill(selector, value)
  }
  await page.keyboard.press("Enter")
  await page.waitForTimeout(4000)
  if (await page.locator('input[type="password"]').count()) {
    await page.fill('input[type="password"]', identity.password)
    await page.keyboard.press("Enter")
    await page.waitForTimeout(5000)
  }
  let mail = await waitMessage(identity.mailToken, seen, sixDigits, resend ? 75000 : 150000)
  if (!mail && resend) {
    const again = page.getByRole("button", { name: /resend/i }).or(page.getByRole("link", { name: /resend/i })).first()
    if (await again.click({ timeout: 10000 }).then(() => true, () => false)) identity.resent = true
    mail = await waitMessage(identity.mailToken, seen, sixDigits, 120000)
  }
  if (!mail) {
    // lost mail only when the hosted page really is waiting for the code; any other stall is judged as usual
    if (await page.locator(CODE_INPUTS).count()) throw new HarnessError("mail_lost: the sign-in page waits for the code but none reached the disposable inbox")
    throw new Error("no verification code arrived in the disposable inbox")
  }
  const code = sixDigits(mail)
  const boxes = page.locator('input[inputmode="numeric"], input[name="code"], input[autocomplete="one-time-code"]')
  if ((await boxes.count()) > 1) (await boxes.first().click(), await page.keyboard.type(code))
  else await boxes.first().fill(code)
  await page.keyboard.press("Enter").catch(() => {})
}

/** From the console's sign-in redirect (the hosted page is showing): sign up with this identity and come back.
 * `resend` is only for sign-ups that are a fixture, never for a row whose behaviour is the sign-up. */
export async function completeSignUp(origin, page, file, identity, seen = new Set(), { resend = false } = {}) {
  await page.getByRole("link", { name: "Sign up" }).waitFor({ timeout: 90000 }).catch(async () => {
    const limited = await throttled(page)
    if (limited) throw new HarnessError(`the sign-in provider is limiting this runner: ${limited}`)
    fail(`no Sign up link on the sign-in page at ${where(page)}: ${await textOf(page)}`)
  })
  identity.stage = "submitted"
  saveIdentity(file, identity)
  try {
    await signUpForm(page, identity, seen, resend)
    await page.waitForURL((url) => onConsole(origin, url), { waitUntil: "domcontentloaded", timeout: 180000 })
  } catch (error) {
    const limited = await throttled(page)
    if (limited) throw new HarnessError(`the sign-in provider is limiting this runner: ${limited}`)
    if (error instanceof HarnessError) throw error
    if (/mail\.tm/.test(error.message)) throw new HarnessError(`the disposable mail service failed: ${scrub(error.message)}`)
    throw new CheckFailed(`sign-up did not come back to the console: ${scrub(error.message).split("\n")[0]}; at ${where(page)}: ${await textOf(page)}`)
  }
  identity.stage = "callback"
  saveIdentity(file, identity)
}

/** Open the console signed out and create the account. -> /api/v1/me data. */
export async function signUp(origin, page, file, identity, options) {
  await page.goto(origin + "/")
  await completeSignUp(origin, page, file, identity, new Set(), options)
  return verified(origin, page, file, identity)
}

export async function verified(origin, page, file, identity) {
  const account = await until(async () => {
    const answer = await me(origin, page)
    return answer.status === 200 && answer.data
  }, 45000, "GET /api/v1/me answers 200 after sign-up", 2000)
  identity.stage = "verified"
  identity.account_id = account.id ?? account.user_id ?? ""
  identity.stored_email = account.email ?? identity.email
  saveIdentity(file, identity)
  return account
}

/**
 * Whatever the hosted pages ask (email, password, emailed code), in the order they ask it, until the console is back.
 * Also handles the "Sign in again" button the delete page shows for an old sign-in. Each field is filled once, after
 * it has been on the same page for a few seconds (the hosted form collects its browser signals first and a page on its
 * way out loses what is typed).
 */
export async function signIn(origin, page, identity, { timeout = 240000 } = {}) {
  const seen = new Set()
  try {
    for (const message of (await mailtm("/messages", identity.mailToken))["hydra:member"] ?? []) seen.add(message.id)
  } catch (error) {
    throw new HarnessError(`the disposable mail service failed: ${scrub(error.message)}`)
  }
  const again = page.getByRole("link", { name: "Sign in again" }).or(page.getByRole("button", { name: "Sign in again" })).first()
  const done = new Set()
  const settled = async (selector) => {
    const before = page.url()
    if (!(await page.locator(selector).count().catch(() => 0))) return false
    await page.waitForTimeout(6000)
    return page.url() === before && (await page.locator(selector).count().catch(() => 0)) > 0
  }
  if (onConsole(origin, new URL(page.url()))) await again.click({ timeout: 15000 }).catch(() => {})
  const end = Date.now() + timeout
  while (Date.now() < end) {
    await page.waitForTimeout(2000)
    const url = new URL(page.url())
    if (onConsole(origin, url)) {
      if (done.size) return [...done]
      if (await again.isVisible().catch(() => false)) await again.click().catch(() => {})
      else if ((await me(origin, page)).status === 200) return [...done]
      continue
    }
    const limited = await throttled(page)
    if (limited) throw new HarnessError(`the sign-in provider is limiting this runner: ${limited}`)
    if (done.has("password") && !done.has("password-again") && (await page.getByText("Invalid email or password").count().catch(() => 0)) && (await settled('input[type="password"]:visible'))) {
      await page.fill('input[type="password"]:visible', identity.password)
      await page.keyboard.press("Enter")
      done.add("password-again")
    } else if (!done.has("code") && (await settled(CODE_INPUTS))) {
      const mail = await waitMessage(identity.mailToken, seen, (message) => /\b\d{6}\b/.test(message.text ?? ""), 120000)
      if (!mail) fail("no sign-in code arrived in the inbox within 120s")
      const code = mail.text.match(/\b(\d{6})\b/)[1]
      const boxes = page.locator(CODE_INPUTS)
      if ((await boxes.count()) > 1) (await boxes.first().click(), await page.keyboard.type(code))
      else await boxes.first().fill(code)
      await page.keyboard.press("Enter").catch(() => {})
      done.add("code")
    } else if (!done.has("password") && (await settled('input[type="password"]:visible'))) {
      await page.fill('input[type="password"]:visible', identity.password)
      await page.keyboard.press("Enter")
      done.add("password")
    } else if (!done.has("email") && !done.has("password") && (await settled('input[name="email"]:not([readonly]):visible'))) {
      await page.fill('input[name="email"]:not([readonly]):visible', identity.email)
      await page.keyboard.press("Enter")
      done.add("email")
    }
  }
  fail(`signing in did not come back to the console within ${timeout / 1000}s: at ${where(page)} after ${[...done].join(",") || "no step"}: ${await textOf(page)}`)
}
