// Fixture: only the disposable inbox of an account that does not exist yet (an invitee). args {identity}.
import { ensureInbox } from "./authkit.mjs"
import { drive } from "./lib.mjs"

await drive(async (h) => {
  const identity = await ensureInbox(h.args.identity)
  return { email: identity.email }
})
