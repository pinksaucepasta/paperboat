// Fixture: one console API call with the stored session's cookies (no browser). args {method, path, body}.
// The rotated session cookie, if any, is saved back. The answer goes only to the controller process, never to a log.
import { randomUUID } from "node:crypto"
import { drive, writePrivate } from "./lib.mjs"

await drive(async (h) => {
  const { method, path, body } = h.args
  const context = await h.playwright.request.newContext({ storageState: h.input.state })
  try {
    const response = await context.fetch(h.origin + path, {
      method,
      headers: {
        origin: h.origin,
        accept: "application/json",
        ...(method === "GET" ? {} : { "idempotency-key": body?.operation_id ?? randomUUID() }),
        ...(body === null || body === undefined ? {} : { "content-type": "application/json" }),
      },
      ...(body === null || body === undefined ? {} : { data: JSON.stringify(body) }),
      maxRedirects: 0,
      failOnStatusCode: false,
      timeout: 60000,
    })
    const text = await response.text()
    let json = null
    try {
      json = text ? JSON.parse(text) : null
    } catch {
      json = { non_json_body: text.slice(0, 500) }
    }
    writePrivate(h.input.state, JSON.stringify(await context.storageState()))
    return { status: response.status(), json }
  } finally {
    await context.dispose()
  }
})
