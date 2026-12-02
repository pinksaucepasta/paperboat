// The hosted sign-up/sign-in pages and the disposable inbox, for throwaway accounts. The inbox calls and the sign-up
// form are tools/device-smoke/console_signup.mjs, staged beside the drivers. An identity file (mode 0600, on this
// runner only) holds {email, password, mailToken, stage, account_id}. Nothing in it is ever printed except the
// address, which goes to the controller in the result so it can be registered as a secret before anything is logged.
import { randomBytes } from "node:crypto"
import { existsSync, readFileSync } from "node:fs"
import { listMessages, newInbox, readMessage, waitMessage } from "./console_signup.mjs"
import { CheckFailed, HarnessError, fail, scrub, textOf, until, where, writePrivate } from "./lib.mjs"
import { INVALID, newestUnused, submitCodes } from "./codes.mjs"

export { listMessages, readMessage, waitMessage }

export const readIdentity = (file) => JSON.parse(readFileSync(file, "utf8"))
export const saveIdentity = (file, identity) => writePrivate(file, JSON.stringify(identity))

/** Health check before a sign-up: the mail service answers for this very inbox. */
async function healthy(identity) {
  try {
    await listMessages(identity.mailToken)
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

const EMAIL = 'input[name="email"]:visible'
const PASSWORD = 'input[type="password"]:visible'
const CODE_BOXES = 'input[inputmode="numeric"], input[name="code"], input[autocomplete="one-time-code"]'
const CODE_STEP_WAIT = 45000
export const PASSWORD_STALL = "the hosted sign-up page did not advance past the password step"

const present = async (page, selector) => (await page.locator(selector).count().catch(() => 0)) > 0

/** The hosted page is asking for the emailed code. Its boxes can be visually hidden, so without a visible one they
 * count only once the password field is gone. */
const asksForCode = async (page) => (await present(page, CODE_INPUTS)) || (!(await present(page, PASSWORD)) && (await present(page, CODE_BOXES)))

async function reaches(page, condition, timeout) {
  for (const end = Date.now() + timeout; ; await page.waitForTimeout(500)) {
    if (await condition()) return true
    if (Date.now() >= end) return false
  }
}

// a hosted step collects its browser signals first: what is typed or sent the moment it appears can be lost
const STEP_SETTLE = 3000

async function submitPassword(page, identity) {
  await page.waitForTimeout(STEP_SETTLE)
  await page.fill(PASSWORD, identity.password)
  await page.keyboard.press("Enter")
}

/** Sign up -> email and name -> password -> the page that asks for the emailed code. Each step is waited for. A
 * password step that stays is submitted once more only for a fixture sign-up (`resubmit`), which records it. */
export async function toCodeStep(page, file, identity, resubmit, wait = CODE_STEP_WAIT) {
  await page.getByRole("link", { name: "Sign up" }).click()
  await reaches(page, () => present(page, EMAIL), wait)
  await page.waitForTimeout(STEP_SETTLE)
  for (const [selector, value] of [['input[name="email"]', identity.email], ['input[name="first_name"]', "Golden"], ['input[name="last_name"]', "Path"]]) {
    if (await page.locator(selector).count()) await page.fill(selector, value)
  }
  await page.keyboard.press("Enter")
  await reaches(page, async () => (await present(page, PASSWORD)) || (await asksForCode(page)), wait)
  if (await present(page, PASSWORD)) {
    await submitPassword(page, identity)
    if (!(await reaches(page, () => asksForCode(page), wait)) && resubmit && (await present(page, PASSWORD))) {
      identity.password_resubmitted = true
      saveIdentity(file, identity)
      console.error(`step: ${PASSWORD_STALL}: submitting it once more`)
      await submitPassword(page, identity)
      await reaches(page, () => asksForCode(page), wait)
    }
  }
  if (await asksForCode(page)) return
  if (await present(page, PASSWORD)) {
    // a fixture sign-up that cannot get past the hosted page is setup trouble; a row's own sign-up fails
    if (resubmit) throw new HarnessError(PASSWORD_STALL)
    throw new Error(PASSWORD_STALL)
  }
  throw new Error("the hosted sign-up page never asked for the emailed code")
}

/** The hosted sign-up form (as tools/device-smoke/console_signup.mjs drives it) and the emailed code. With `resend`
 * (a fixture sign-up), a password step that stays is submitted once more, and a code that has not come after 75s
 * (delivered ones take 20-40s; a lost one never comes) is asked for again once; the identity records both. */
async function signUpForm(page, file, identity, seen, resend) {
  await toCodeStep(page, file, identity, resend)
  const asked = Date.now()
  let mail = await waitMessage(identity.mailToken, seen, sixDigits, resend ? 75000 : 150000)
  console.error(`step: the code mail ${mail ? "arrived" : "did not arrive"} ${Math.round((Date.now() - asked) / 1000)}s after the code page`)
  if (!mail && resend) {
    const again = page.getByRole("button", { name: /resend/i }).or(page.getByRole("link", { name: /resend/i })).first()
    if (await again.click({ timeout: 10000 }).then(() => true, () => false)) identity.resent = true
    mail = await waitMessage(identity.mailToken, seen, sixDigits, 120000)
  }
  if (!mail) {
    // lost mail only when the hosted page really is waiting for the code; any other stall is judged as usual
    if (await asksForCode(page)) throw new HarnessError("mail_lost: the sign-in page waits for the code but none reached the disposable inbox")
    throw new Error("no verification code arrived in the disposable inbox")
  }
  const boxes = page.locator('input[inputmode="numeric"], input[name="code"], input[autocomplete="one-time-code"]')
  const enter = async (code) => {
    if ((await boxes.count()) > 1) (await boxes.first().click(), await page.keyboard.type(code))
    else await boxes.first().fill(code)
    await page.keyboard.press("Enter").catch(() => {})
  }
  // the hosted page may refuse the code it was given ("Invalid one-time code"): the newest unused mail is read and tried
  const rejected = async () => {
    const started = Date.now()
    while (Date.now() < started + 15000) {
      if (!(await asksForCode(page).catch(() => true))) return false // the page has moved on
      // the old error text may still be showing for a moment after a new submit: only a refusal that lasts counts
      if (Date.now() > started + 3000 && INVALID.test(await textOf(page).catch(() => ""))) return true
      await page.waitForTimeout(500)
    }
    return false
  }
  const readNewest = async (submitted) => {
    const end = Date.now() + 60000
    while (Date.now() < end) {
      const messages = []
      for (const summary of await listMessages(identity.mailToken)) {
        const message = await readMessage(identity.mailToken, summary.id)
        messages.push({ createdAt: message.createdAt ?? summary.createdAt, code: sixDigits(message) })
      }
      const code = newestUnused(messages, submitted)
      if (code) return code
      await new Promise((resolve) => setTimeout(resolve, 4000))
    }
    return null
  }
  const outcome = await submitCodes({ code: sixDigits(mail), submit: enter, rejected, readNewest })
  if (outcome.submitted.length > 1) identity.codes_tried = outcome.submitted.length
}

/** AuthKit may offer passkey enrollment after the password (seen 2026-12-01, as tools/device-smoke/console_session.mjs): skip it. */
export async function skipPasskey(page) {
  if (!/passkey\/enroll/.test(page.url())) return
  await page.getByText(/skip for now/i).first().click({ timeout: 15000 }).catch(() => {})
}

/** Wait for the console after the sign-up form, skipping the passkey page on the way. */
async function toConsole(origin, page, timeout = 180000) {
  const end = Date.now() + timeout
  while (!onConsole(origin, new URL(page.url()))) {
    if (Date.now() > end) throw new Error(`page.waitForURL: Timeout ${timeout}ms exceeded.`)
    await skipPasskey(page)
    await page.waitForTimeout(1000)
  }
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
    await signUpForm(page, file, identity, seen, resend)
    await toConsole(origin, page)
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
    for (const message of await listMessages(identity.mailToken)) seen.add(message.id)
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
    await skipPasskey(page)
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
      const asked = Date.now()
      const mail = await waitMessage(identity.mailToken, seen, (message) => /\b\d{6}\b/.test(message.text ?? ""), 120000)
      console.error(`step: the sign-in code mail arrived ${Math.round((Date.now() - asked) / 1000)}s after the code page`)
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
