// Fixture cleanup: delete every machine of a throwaway account, then the account, and prove the session is gone.
// args {identity: <file>, signin?: false}. The session state is the account's own. The server asks for a sign-in from
// the last five minutes. With signin:false this never signs in (it takes no sign-in slot): when the session is too old
// it answers {needs_signin: true} (with the machines it already removed) and the caller runs it again with a slot.
import { randomUUID } from "node:crypto"
import { existsSync } from "node:fs"
import { me, readIdentity, signIn } from "./authkit.mjs"
import { drive, fail, textOf, until, where } from "./lib.mjs"

const items = (data) => (Array.isArray(data) ? data : (data?.items ?? data?.machines ?? []))

await drive(async (h) => {
  if (!existsSync(h.args.identity)) return { deleted: false, never_created: true }
  const identity = readIdentity(h.args.identity)
  if (identity.stage === "inbox") return { deleted: false, never_created: true }
  const origin = h.origin
  const page = await h.page()
  const renew = h.args.signin !== false
  const headers = () => ({ origin, "idempotency-key": randomUUID() })

  const openDeletePage = async () => {
    await page.goto(origin + "/account/delete")
    const confirm = page.locator("#confirm-email")
    if (!(await confirm.waitFor({ timeout: 20000 }).then(() => true, () => false))) {
      if (!renew) return false
      h.step("sign in again for the delete page")
      await signIn(origin, page, identity)
      await page.goto(origin + "/account/delete")
      await confirm.waitFor({ timeout: 60000 }).catch(async () => fail(`the delete page has no confirmation field at ${where(page)}: ${await textOf(page)}`))
    }
    return true
  }

  h.step("open the delete page")
  if (!(await openDeletePage())) return { needs_signin: true, machines_removed: 0, machines_listed: 0 }

  h.step("remove the account's machines")
  let removed = 0
  const listed = await page.request.get(origin + "/api/v1/machines", { failOnStatusCode: false })
  const machines = listed.ok() ? items((await listed.json()).data) : []
  const failures = []
  for (const machine of machines) {
    const answer = await page.request.delete(`${origin}/api/v1/machines/${encodeURIComponent(machine.id)}`, { headers: headers(), failOnStatusCode: false, timeout: 60000 })
    if (answer.ok() || answer.status() === 404) removed++
    else failures.push(`${machine.id} HTTP ${answer.status()}`)
  }

  h.step("delete the account")
  const stored = (await me(origin, page)).data?.email ?? identity.stored_email ?? identity.email
  let status = 0
  let code = ""
  page.on("response", async (response) => {
    if (new URL(response.url()).pathname !== "/api/v1/account" || response.request().method() !== "DELETE") return
    status = response.status()
    if (status !== 204) code = (await response.json().catch(() => null))?.error?.code ?? ""
  })
  for (let attempt = 0; attempt < 2 && status !== 204; attempt++) {
    if (attempt) {
      if (!renew) return { needs_signin: true, machines_removed: removed, machines_listed: machines.length }
      h.step("sign in again, the sign-in was too old")
      await signIn(origin, page, identity)
      await openDeletePage()
    }
    status = 0
    await page.fill("#confirm-email", stored, { timeout: 20000 })
    await page.getByRole("button", { name: "Delete my account" }).click()
    await until(() => status !== 0, 90000, "the account deletion request answers")
    if (status !== 204 && code !== "reauthentication_required") break
  }
  if (status !== 204) fail(`account deletion answered ${status} ${code}; machines not removed: ${failures.join(", ") || "none"}`)
  await page.waitForURL(/\/auth\/deleted/, { timeout: 60000 }).catch(() => {})
  const after = await me(origin, page)
  if (after.status === 200) fail("the account still answers /api/v1/me after deletion")
  return { deleted: true, machines_removed: removed, machines_listed: machines.length, machine_failures: failures }
})
