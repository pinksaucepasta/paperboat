// Browser check: inviting into a team whose seats are taken, and who can use a machine added to a team, against
// scripts/pages-stub.mjs with the seats answered here:
//   ORIGIN=<console on the stub> PW_CHROMIUM=<chromium> [PW_MODULE=<playwright-core index.mjs>] [SHOTS=<dir>] node scripts/check-invite-seats.mjs
import { mkdirSync } from "node:fs"

const { chromium } = await import(process.env.PW_MODULE ?? "playwright-core")
const origin = process.env.ORIGIN ?? "http://127.0.0.1:3171"
const shots = process.env.SHOTS
if (shots) mkdirSync(shots, { recursive: true })
const browser = await chromium.launch(process.env.PW_CHROMIUM ? { executablePath: process.env.PW_CHROMIUM } : {})
let failed = 0
const expect = (ok, what) => {
  if (!ok) throw new Error(what)
}

/** A page of Acme as `scenario`, with `seats` over the stub's billing; `pay` answers a purchase. */
async function step(name, { scenario = "rows", seats = {}, pay = () => 200, access, stub }, run) {
  const context = await browser.newContext({ viewport: { width: 1100, height: 800 }, reducedMotion: "reduce" })
  await context.addCookies([
    { name: "pb-dev-session", value: scenario, url: origin },
    { name: "pb-workspace", value: "acme", url: origin },
    // The page's first read of the seats is the console server's, which no browser route answers.
    {
      name: "pb-seats",
      value: encodeURIComponent(JSON.stringify({ seats_bought: 7, seats_used: 7, ...seats })),
      url: origin,
    },
    ...(stub ? [{ name: "pb-stub", value: stub, url: origin }] : []),
  ])
  const world = { price: 600, bought: 7, used: 7, buys: [], invited: [], asked: [] }
  const refusal = (status, code, message) => ({ status, json: { error: { code, message } } })
  await context.route(/\/api\/v1\/billing\/workspaces\/teams\/acme$/, async (route) => {
    const response = await route.fetch()
    const { data } = await response.json()
    await route.fulfill({
      json: { data: { ...data, seats_bought: world.bought, seats_used: world.used, ...seats } },
    })
  })
  await context.route(/\/teams\/acme\/seats(\/preview.*)?$/, async (route) => {
    const price = {
      amount_due_now: world.price,
      currency: "usd",
      next_invoice_amount: 12000,
      next_invoice_at: "2027-01-12T00:00:00Z",
      product_code: "team-month",
      seats_bought: world.bought,
      priced_at: 1798700000,
    }
    if (route.request().method() === "POST") {
      const { quantity, shown } = route.request().postDataJSON()
      world.shown = shown
      world.buys.push(quantity)
      await new Promise((resolve) => setTimeout(resolve, 300))
      const status = pay()
      if (status === 409) {
        world.price = 750
        return route.fulfill(
          refusal(409, "seats_changed", "The price or the seats just changed. Check the new price, then try again."),
        )
      }
      if (status !== 200)
        return route.fulfill(
          refusal(
            402,
            "payment_required",
            "Payment failed. Update your payment method in Manage billing, then try again.",
          ),
        )
      world.bought = quantity
    }
    await route.fulfill({ json: { data: price } })
  })
  await context.route(/\/teams\/acme\/invitations\/check$/, (route) =>
    route.fulfill({
      json: {
        data: {
          items: route
            .request()
            .postDataJSON()
            .emails.map((email) =>
              email.startsWith("in@")
                ? {
                    email,
                    seat: false,
                    refused: { code: "already_member", message: "This person is already in the team." },
                  }
                : { email, seat: true },
            ),
        },
      },
    }),
  )
  await context.route(/\/api\/v1\/teams\/acme\/invitations$/, async (route) => {
    if (route.request().method() !== "POST") return route.fallback()
    const { email } = route.request().postDataJSON()
    if (email.startsWith("bad@"))
      return route.fulfill(refusal(409, "domain_not_verified", "This team invites only addresses of its own domains."))
    world.invited.push(email)
    world.used++
    await route.fulfill({
      json: {
        data: {
          invitation_id: `inv_${email}`,
          team_id: "acme",
          account_id: "",
          role: "member",
          generation: 2,
          expires_at: "2027-01-30T00:00:00Z",
        },
      },
    })
  })
  if (access)
    await context.route(/\/workspaces\/acme\/policy\/explain$/, (route) =>
      route.fulfill({ json: { data: { new_machine: access } } }),
    )
  const page = await context.newPage()
  page.on("request", (request) => world.asked.push(new URL(request.url()).pathname))
  page.setDefaultTimeout(60_000)
  const dialog = page.getByRole("dialog")
  const invite = async (emails) => {
    await page.goto(`${origin}/team?team=acme`, { timeout: 90_000 })
    await page.getByRole("button", { name: "Invite members" }).click()
    if (emails) await dialog.getByLabel("Email addresses").fill(emails)
  }
  const says = (text) => dialog.getByText(text).first().waitFor()
  const picture = (file) => (shots ? page.screenshot({ path: `${shots}/${file}.png` }) : undefined)
  try {
    await run({ page, dialog, world, invite, says, picture })
    console.log(`PASS  ${name}`)
  } catch (error) {
    failed++
    await picture(`failed-${name.replace(/\W+/g, "-").slice(0, 40)}`)
    console.log(`FAIL  ${name}: ${error.message.split("\n").slice(0, 4).join(" ")} (at ${page.url()})`)
  }
  await context.close()
}
const add = (dialog, count) =>
  dialog.getByRole("button", { name: `Add ${count} ${count === 1 ? "seat" : "seats"} and invite`, exact: true })

await step("the owner adds the seat in the window, once on a double click", {}, async (it) => {
  await it.invite("new@example.test")
  await it.says("1 invitation needs 1 more seat.")
  await it.says(/\$6 now · then \$120 on/)
  await it.says(/\$15 per seat each month/)
  await it.picture("seats-full-owner")
  await add(it.dialog, 1).dblclick()
  await it.dialog.waitFor({ state: "detached" })
  expect(JSON.stringify(it.world.buys) === "[8]", `bought: ${it.world.buys}`)
  expect(it.world.shown?.amount_due_now === 600, `shown: ${JSON.stringify(it.world.shown)}`)
  expect(it.world.invited.join() === "new@example.test", `invited: ${it.world.invited}`)
})
await step(
  "a failed payment sends nothing, and the addresses are there after Billing",
  { pay: () => 402 },
  async (it) => {
    await it.invite("new@example.test, two@example.test")
    await add(it.dialog, 2).click()
    await it.says(/No invitation was sent\./)
    await it.picture("payment-failed")
    expect(it.world.invited.length === 0, `invited: ${it.world.invited}`)
    await it.dialog.getByRole("button", { name: "Open Billing" }).click()
    await it.page.waitForURL(`${origin}/billing`)
    await it.invite()
    const kept = await it.dialog.getByLabel("Email addresses").inputValue()
    expect(kept === "new@example.test, two@example.test", `kept: ${kept}`)
  },
)
await step("an address that fails after the payment is named and needs no new seat", {}, async (it) => {
  await it.invite("new@example.test, bad@example.test")
  await add(it.dialog, 2).click()
  await it.says("This team invites only addresses of its own domains.")
  await it.dialog.getByRole("button", { name: "Send invitation", exact: true }).waitFor()
  await it.picture("one-failed")
  expect(JSON.stringify(it.world.buys) === "[9]", `bought: ${it.world.buys}`)
})
await step("with a free seat it only invites", { seats: { seats_bought: 9 } }, async (it) => {
  await it.invite("new@example.test")
  await it.says(/2 free seats\./)
  await it.picture("seat-free")
  await it.dialog.getByRole("button", { name: "Send invitation", exact: true }).click()
  await it.dialog.waitFor({ state: "detached" })
  expect(it.world.buys.length === 0 && it.world.invited.length === 1, `bought: ${it.world.buys}`)
})
const answers = [409, 200]
await step("a price that changed is shown and asked again", { pay: () => answers.shift() }, async (it) => {
  await it.invite("new@example.test")
  await add(it.dialog, 1).click()
  await it.says(/The price or the seats just changed\./)
  await it.says(/\$7\.50 now/)
  await it.picture("price-changed")
  expect(it.world.invited.length === 0, `invited: ${it.world.invited}`)
  await add(it.dialog, 1).click()
  await it.dialog.waitFor({ state: "detached" })
  expect(it.world.shown?.amount_due_now === 750, `shown: ${JSON.stringify(it.world.shown)}`)
})
await step("an address the server refuses is named before anything is paid", {}, async (it) => {
  await it.invite("new@example.test, in@example.test")
  await it.says("This person is already in the team.")
  await it.picture("refused-before-paying")
  expect(await it.dialog.locator('button[type="submit"]').isDisabled(), "the purchase is active")
  await it.dialog.getByLabel("Email addresses").fill("new@example.test")
  await add(it.dialog, 1).waitFor()
  expect(it.world.buys.length === 0, `bought: ${it.world.buys}`)
})
await step("a window closed while sending still says what failed and what was bought", {}, async (it) => {
  await it.invite("bad@example.test")
  await add(it.dialog, 1).click()
  await it.page.keyboard.press("Escape")
  await it.says("1 seat was bought. It stays with the team.")
  await it.says("bad@example.test")
  await it.picture("closed-while-sending")
  await it.dialog.getByRole("button", { name: "Done" }).click()
  await it.dialog.waitFor({ state: "detached" })
})
await step("a server without billing offers no seats and asks nothing about them", { stub: "selfhost" }, async (it) => {
  await it.invite("new@example.test")
  const send = it.dialog.locator('button[type="submit"]')
  await it.page.waitForTimeout(1000)
  expect(!/seat/i.test(await it.dialog.innerText()), "the window speaks of seats")
  await send.click()
  await it.page.waitForFunction(() => !document.querySelector("#invite-emails"))
  expect(it.world.invited.length === 1, `invited: ${it.world.invited}`)
  const wrong = it.world.asked.filter((path) => /^\/api\/.*(billing|invitations\/check)/.test(path))
  expect(wrong.length === 0, `asked: ${wrong}`)
})
await step(
  "an admin sees who can add seats and cannot send",
  { scenario: "admin", seats: { can_manage: false } },
  async (it) => {
    await it.invite("new@example.test")
    await it.says(/Ask Ben Osei or a billing admin to add seats\./)
    await it.picture("seats-full-admin")
    expect(await it.dialog.getByRole("button", { name: "Send invitation" }).isDisabled(), "Send is active")
  },
)
await step("granted seats: what Billing says", { seats: { granted: true, seats_granted: 7 } }, async (it) => {
  await it.invite("new@example.test")
  await it.says(/7 seats granted\. Subscribe to change seats\./)
  await it.picture("seats-granted")
  expect(await it.dialog.getByRole("button", { name: "Send invitation" }).isDisabled(), "Send is active")
})
for (const [file, access, text] of [
  ["nobody", { you: false, people: 0 }, /Nobody yet\. An owner or admin of Acme/],
  [
    "everyone",
    { you: true, people: 5, everyone: true, names: ["ana@example.test"] },
    /Everyone in Acme, by the team’s/,
  ],
])
  await step(`who can use a new machine: ${file}`, { access }, async (it) => {
    await it.page.goto(`${origin}/machines`, { timeout: 90_000 })
    await it.page.getByRole("button", { name: "Add machine" }).first().click()
    await it.says(text)
    await it.picture(`new-machine-${file}`)
  })

await browser.close()
process.exit(failed ? 1 : 0)
