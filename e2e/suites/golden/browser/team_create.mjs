// Fixture: the session's account buys a team (Stripe test Checkout). args {slug, seats, checkoutUrl?, email?}.
// With checkoutUrl (from `pb team create`) that Checkout is paid; otherwise the console's Create team flow makes it.
// With email, that address is invited once the team is active. With strict, any 5xx on the way is a failure (a row
// asserting "no 5xx"); as another row's setup the 5xx are only reported.
import { drive } from "./lib.mjs"
import { createPaidTeam, invite, payTeam, teamState } from "./team.mjs"

await drive(async (h) => {
  const page = await h.page({ viewport: { width: 1280, height: 1600 } })
  const { slug, seats, checkoutUrl, email } = h.args
  h.step("buy the team in the Stripe sandbox")
  if (checkoutUrl) {
    await page.goto(checkoutUrl)
    await payTeam(h, page, slug, seats)
  } else await createPaidTeam(h, page, slug, seats)
  const state = await teamState(h, page, slug)
  if (email) {
    h.step("invite the member")
    await invite(h, page, slug, email)
  }
  if (h.args.strict) h.noServerErrors("creating the team")
  return {
    team_id: state.team_id ?? state.id ?? slug,
    generation: state.generation,
    server_errors: h.serverErrors.slice(0, 8).map((e) => `${e.status} ${e.method} ${e.url} ${e.reference}`),
  }
})
