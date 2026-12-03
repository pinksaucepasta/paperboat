// What "a console page rendered" means for every golden browser row: the navigation answered below 400, the page
// settled (no skeleton left), it is not blank, and it shows no load error, error boundary or raw program value.
import { check, equal, fail, see, textOf, until, where } from "./lib.mjs"

export const PROBLEM = /Couldn[’']t load|Something went wrong|Application error|temporarily unavailable|This page could not be found|Internal server error|isn[’']t available yet/i
export const RAW = /\bundefined\b|\[object Object\]|\bNaN\b|\binternal_error\b|\bInvalid Date\b/

export const main = (page) => page.locator("main:visible").last()

/** Wait until no skeleton is visible and <main> holds text. -> that text. */
export async function settled(page, what, timeout = 45000, away = null) {
  let text = ""
  await until(async () => {
    if (away && (await away())) return true // sent to sign-in: no console text
    if (await page.locator('[data-slot="skeleton"]:visible').count()) return false
    text = (await main(page).innerText({ timeout: 3000 }).catch(() => "")).trim()
    return text.length > 0
  }, timeout, `${what}: the page finishes loading (no skeleton, not blank) at ${where(page)}`).catch(async (error) => fail(`${error.message}; the page shows: ${await textOf(page)}`))
  return text
}

export function sound(text, what) {
  const problem = PROBLEM.exec(text)
  check(!problem, `${what}: the page shows "${problem?.[0]}": ${text.replace(/\s+/g, " ").slice(0, 200)}`)
  const raw = RAW.exec(text)
  check(!raw, `${what}: the page shows the raw value "${raw?.[0]}": ${text.replace(/\s+/g, " ").slice(Math.max(0, (raw?.index ?? 0) - 80), (raw?.index ?? 0) + 80)}`)
}

/** Open a console path and require a rendered, settled, sound page. -> the text of <main>. */
export async function open(h, page, path, { what = path, expect = [], timeout = 45000, reauth = false } = {}) {
  const response = await page.goto(h.origin + path, { waitUntil: "domcontentloaded" })
  check(!response || response.status() < 400, `${what}: ${path} answered HTTP ${response?.status()}`)
  equal(new URL(page.url()).pathname, new URL(h.origin + path).pathname, `${what}: the address after opening ${path}`)
  const away = reauth ? () => atSignIn(h, page).catch(() => false) : null // an old sign-in is sent to sign-in on purpose
  await settled(page, what, timeout, away)
  for (const wanted of expect) await see(page, typeof wanted === "string" ? main(page).getByText(wanted, { exact: false }) : wanted(page), `${what}: ${typeof wanted === "string" ? `"${wanted}"` : "its content"}`, timeout)
  const text = await settled(page, what, timeout, away)
  if (reauth && !text) return text // at sign-in
  sound(text, what)
  return text
}

/** The sign-in provider's page (or the console's own sign-in route), not a console page and not blank. */
export const atSignIn = async (h, page) => {
  const url = new URL(page.url())
  if (url.origin === h.origin && !url.pathname.startsWith("/auth/")) return false
  return (await page.locator('input[name="email"], input[type="email"]').count()) > 0
}

export const sessionCookies = async (context, origin) =>
  (await context.cookies(origin)).filter((cookie) => /^(__Host-pb-session|pb-dev-session)$/.test(cookie.name))
