import { afterEach, expect, test } from "bun:test"
import { createTeam } from "@/lib/teams"

const realFetch = globalThis.fetch
afterEach(() => (globalThis.fetch = realFetch))

test("a new team is sent with its operation ID as the Idempotency-Key, which the server asks for", async () => {
  let sent: RequestInit = {}
  globalThis.fetch = (async (_: unknown, init: RequestInit) => {
    sent = init
    return Response.json({ data: { team_id: "acme" } }, { status: 201 })
  }) as typeof fetch
  await createTeam("acme", "Acme")
  const key = new Headers(sent.headers).get("idempotency-key")
  expect(key).toBeTruthy()
  expect(JSON.parse(sent.body as string)).toEqual({ operation_id: key, team_id: "acme", name: "Acme" })
})
