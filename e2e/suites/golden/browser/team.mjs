// Teams in the console: a paid team through Stripe's TEST-MODE Checkout, inviting and joining.
import { randomUUID } from "node:crypto"
import { HarnessError, check, fail, scrub, textOf, until, where } from "./lib.mjs"
import { payTestCheckout, testCheckoutURL } from "./stripe_pay.mjs"

export async function apiGet(h, page, path) {
  const reply = await page.request.get(`${h.origin}/api/v1/${path}`, { failOnStatusCode: false })
  return { status: reply.status(), data: reply.ok() ? (await reply.json()).data : null }
}

export async function apiPost(h, page, path, body) {
  const operation = `operation_${randomUUID().replace(/-/g, "")}`
  const reply = await page.request.post(`${h.origin}/api/v1/${path}`, {
    headers: { origin: h.origin, "idempotency-key": operation },
    data: { operation_id: operation, ...body },
    failOnStatusCode: false,
  })
  const answer = await reply.json().catch(() => null)
  return { status: reply.status(), data: answer?.data ?? null, code: answer?.error?.code ?? "" }
}

/** On a Checkout page: pay with the 4242 test card, come back, and wait until the team and its subscription are active. */
export async function payTeam(h, page, slug, seats) {
  await page.waitForURL((url) => url.hostname === "checkout.stripe.com", { timeout: 90000, waitUntil: "commit" }).catch(async () => fail(`no Checkout opened for the team: at ${where(page)}: ${await textOf(page)}`))
  if (!testCheckoutURL(page.url())) throw new HarnessError("the team Checkout is not a Stripe test-mode session: refusing to continue")
  try {
    await payTestCheckout(page)
  } catch (error) {
    fail(`paying the team's test Checkout: ${scrub(error.message).split("\n")[0]}`)
  }
  let billing = null
  await until(async () => {
    billing = (await apiGet(h, page, `billing/workspaces/teams/${slug}`)).data
    return billing?.state === "active"
  }, 180000, "the paid team's subscription becomes active", 3000)
  check(billing.seats_bought === seats, `the team has ${billing.seats_bought} seats, ${seats} were bought`)
}

/** Console: Team -> Create team -> seats -> terms -> Continue to payment. */
export async function createPaidTeam(h, page, slug, seats) {
  await page.goto(`${h.origin}/team`, { waitUntil: "domcontentloaded" })
  const create = page.locator("main:visible").last().getByRole("button", { name: "Create team" }).first()
  await create.waitFor({ timeout: 90000 }).catch(async () => fail(`no Create team button at ${where(page)}: ${await textOf(page)}`))
  const dialog = page.getByRole("dialog")
  for (let i = 0; i < 5 && !(await dialog.count()); i++) {
    await create.click()
    await page.waitForTimeout(1500)
  }
  await dialog.locator("#team-id").fill(slug)
  for (let i = 1; i < seats; i++) await dialog.getByRole("button", { name: "More seats" }).click()
  await dialog.getByRole("checkbox").first().click()
  await dialog.getByRole("button", { name: "Continue to payment" }).click()
  await payTeam(h, page, slug, seats)
}

export async function teamState(h, page, slug) {
  const answer = await apiGet(h, page, `teams/${slug}`)
  check(answer.status === 200, `GET /api/v1/teams/${slug} answered ${answer.status}`)
  return answer.data
}

export async function invite(h, page, slug, email) {
  const state = await teamState(h, page, slug)
  const answer = await apiPost(h, page, `teams/${slug}/invitations`, { expected_generation: state.generation, email })
  check(answer.status >= 200 && answer.status < 300, `inviting answered ${answer.status} ${answer.code}`)
}

/** On /team, signed in as the invitee: Join team, then the page shows the team. */
export async function join(h, page, slug) {
  const card = page.getByText(new RegExp(`invited to join ${slug}\\b`, "i")).first()
  await card.waitFor({ timeout: 60000 }).catch(async () => fail(`/team shows no invitation to ${slug}: at ${where(page)}: ${await textOf(page, 500)}`))
  await page.getByRole("button", { name: "Join team" }).first().click()
  await until(async () => (await apiGet(h, page, `teams/${slug}`)).status === 200, 60000, "the invitee can read the team after joining", 2000)
  await until(async () => {
    const heading = await page.locator("main:visible h1").allInnerTexts().catch(() => [])
    return heading.some((text) => text.trim().toLowerCase() === slug.toLowerCase())
  }, 60000, "the Team page shows the joined team").catch(async (error) => fail(`${error.message}; the page: ${await textOf(page, 500)}`))
}
