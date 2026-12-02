// G-34 fixture: mint a 1-day personal-workspace API token of the GitHub-connected fixture account with its stored console
// session (the same call tools/device-smoke/mint_api_token.mjs makes). args {name}. The token goes only to the controller
// process, which registers it as a secret; the session is never shared with a second place, so its rotation is not raced.
import { randomUUID } from "node:crypto"
import { check, drive, writePrivate } from "./lib.mjs"

await drive(async (h) => {
  const { name } = h.args
  check(/^[A-Za-z0-9._-]{3,64}$/.test(name || ""), "the token name is letters, digits, . _ -")
  const context = await h.playwright.request.newContext({ storageState: h.input.state })
  try {
    const response = await context.fetch(`${h.origin}/api/v1/workspaces/personal/api-tokens`, {
      method: "POST",
      headers: { origin: h.origin, accept: "application/json", "content-type": "application/json", "idempotency-key": randomUUID() },
      data: JSON.stringify({ name, expires_in_days: 1 }),
      maxRedirects: 0,
      failOnStatusCode: false,
      timeout: 60000,
    })
    let body = null
    try {
      body = JSON.parse(await response.text())
    } catch {
      body = null
    }
    writePrivate(h.input.state, JSON.stringify(await context.storageState()))
    const secret = body?.data?.secret ?? body?.data?.token
    check(response.status() === 201 || response.status() === 200, `minting the fixture token answered ${response.status()} ${JSON.stringify(body?.error ?? {}).slice(0, 160)}`)
    check(typeof secret === "string" && secret.length > 20, "the fixture token answer carries no secret")
    return { secret }
  } finally {
    await context.dispose()
  }
})
