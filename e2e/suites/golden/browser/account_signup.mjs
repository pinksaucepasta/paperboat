// Fixture: a new verified console account in this session. args {identity: <file>}.
import { ensureInbox, signUp } from "./authkit.mjs"
import { drive } from "./lib.mjs"

await drive(async (h) => {
  h.step("a disposable inbox")
  const identity = await ensureInbox(h.args.identity)
  h.step("sign up")
  const page = await h.page()
  await signUp(h.origin, page, h.args.identity, identity, { resend: true })
  return { email: identity.email, stored_email: identity.stored_email, account_id: identity.account_id, code_resent: Boolean(identity.resent), password_resubmitted: Boolean(identity.password_resubmitted) }
})
