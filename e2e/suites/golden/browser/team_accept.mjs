// The invitee: Join team and see the team. With link (the one the invitation mail carries), open it, signing up from
// it when there is no account yet; without it (a fixture for a signed-in account) open the console's Team page, which
// is where that link points. args {identity, slug, link?}.
import { completeSignUp, readIdentity, verified } from "./authkit.mjs"
import { check, drive, equal, until } from "./lib.mjs"
import { atSignIn } from "./pages.mjs"
import { join } from "./team.mjs"

await drive(async (h) => {
  const identity = readIdentity(h.args.identity)
  const link = h.args.link
  const page = await h.page()
  h.step(link ? "open the invitation mail's link" : "open the Team page")
  await page.goto(link ?? `${h.origin}/team`)
  const fresh = identity.stage === "inbox"
  if (fresh) {
    check(link, "a new invitee signs up from the invitation mail's link")
    h.step("sign up from the mail's link")
    await until(() => atSignIn(h, page), 60000, "the invitation link asks a new visitor to sign in")
    // the invitation is bound to this address, so a lost code can only be asked for again, never moved to a new inbox
    await completeSignUp(h.origin, page, h.args.identity, identity, new Set(), { resend: true })
  }
  const account = fresh ? await verified(h.origin, page, h.args.identity, identity) : null
  if (fresh) equal(new URL(page.url()).pathname, "/team", "the page after signing up from the mail's link")
  h.step("join the team")
  await join(h, page, h.args.slug)
  h.noServerErrors("accepting the invitation")
  return { signed_up: fresh, code_resent: Boolean(identity.resent), password_resubmitted: Boolean(identity.password_resubmitted), email: identity.email, stored_email: identity.stored_email ?? "", account_id: account?.id ?? identity.account_id ?? "" }
})
