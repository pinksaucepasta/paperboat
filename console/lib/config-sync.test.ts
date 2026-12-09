import { afterEach, expect, test } from "bun:test"
import { readTeamConfigDefault } from "@/lib/config-sync"

const realFetch = globalThis.fetch
afterEach(() => {
  globalThis.fetch = realFetch
})

const answer = (status: number, body: unknown) => {
  globalThis.fetch = (async () => Response.json(body, { status })) as unknown as typeof fetch
}

// After Remove, the refetch answers 404. As an error, React Query kept the removed default on screen, and every
// further Remove was refused "changed; refresh and retry". A missing default is data: none.
test("a team with no config default reads as none, not as an error", async () => {
  answer(404, { error: { code: "not_found_or_forbidden", message: "Configuration default is unavailable." } })
  expect(await readTeamConfigDefault("team-1")).toBeNull()
})

test("other failures stay errors", async () => {
  answer(503, { error: { code: "configuration_default_unavailable", message: "Configuration default is temporarily unavailable." } })
  expect(readTeamConfigDefault("team-1")).rejects.toMatchObject({ status: 503 })
})
