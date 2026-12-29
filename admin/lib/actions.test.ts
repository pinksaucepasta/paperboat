import { afterEach, expect, test } from "bun:test"
import { ApiError, operatorAction, type Role } from "@/lib/api"
import { matchingPages, navigationFor, pagesFor } from "@/lib/sections"

const realFetch = globalThis.fetch
afterEach(() => {
  globalThis.fetch = realFetch
})

test("an operator action sends the target, reason and idempotency key as headers and the body as JSON", async () => {
  let seen: { url: string; init: RequestInit } | undefined
  globalThis.fetch = (async (url: string, init: RequestInit) => {
    seen = { url, init }
    return new Response(null, { status: 204 })
  }) as unknown as typeof fetch
  const out = await operatorAction(
    "POST",
    "/v1/admin/nodes/n1/drain",
    { target: "n1", reason: "Sent spam, 3 reports: ünïcode", key: "key-12345678" },
    { revision: 4 },
  )
  expect(out).toBeUndefined()
  const headers = seen!.init.headers as Record<string, string>
  expect(seen!.url).toBe("/api/v1/admin/nodes/n1/drain")
  expect([headers["operator-target"], headers["operator-reason"], headers["idempotency-key"]]).toEqual([
    "n1",
    "Sent%20spam%2C%203%20reports%3A%20%C3%BCn%C3%AFcode",
    "key-12345678",
  ])
  expect(seen!.init.body).toBe('{"revision":4}')
})

test("a refused operator action fails with the server's message and support reference", async () => {
  globalThis.fetch = (async () =>
    new Response(
      JSON.stringify({
        error: {
          code: "operator_conflict",
          message: "Stale revision.",
          support_reference: "support_0b7c3a52-9d1e-4c8a-8f2b-3e5d7a9c1b64",
        },
      }),
      { status: 409 },
    )) as unknown as typeof fetch
  const error = await operatorAction(
    "PUT",
    "/v1/admin/plans/free",
    { target: "free", reason: "T-1", key: "key-12345678" },
    {},
  ).catch((e: unknown) => e as ApiError)
  expect(error).toBeInstanceOf(ApiError)
  expect([(error as ApiError).status, (error as ApiError).code, (error as ApiError).reference]).toEqual([
    409,
    "operator_conflict",
    "support_0b7c3a52-9d1e-4c8a-8f2b-3e5d7a9c1b64",
  ])
})

test("a lost connection says the action may have been applied", async () => {
  globalThis.fetch = (async () => {
    throw new TypeError("network down")
  }) as unknown as typeof fetch
  const error = (await operatorAction("POST", "/v1/admin/x/y", {
    target: "x",
    reason: "T-1",
    key: "key-12345678",
  }).catch((e: unknown) => e)) as ApiError
  expect(error.status).toBe(0)
  expect(error.message).toContain("may have been applied")
})

test("an internal note travels in the body, beside the reason the customer reads", async () => {
  let init: RequestInit | undefined
  globalThis.fetch = (async (_: string, i: RequestInit) => {
    init = i
    return new Response(null, { status: 204 })
  }) as unknown as typeof fetch
  await operatorAction(
    "POST",
    "/v1/admin/accounts/a/ban",
    { target: "a", reason: "Spam", note: "Third time", key: "key-12345678" },
    { revision: 1 },
  )
  expect(init!.body).toBe('{"revision":1,"note":"Third time"}')
})

test("each role sees only the pages the server lets it read", () => {
  const seen = (role: Role) => pagesFor(role).map((page) => page.title)
  expect(seen("admin")).toEqual([
    "Overview",
    "Errors",
    "Users",
    "Teams",
    "Machines",
    "Abuse",
    "Regions",
    "Servers",
    "Releases",
    "Announcements",
    "Analytics",
    "Audit log",
    "Settings",
  ])
  expect(seen("operations")).toEqual(["Overview", "Machines", "Abuse", "Regions", "Servers", "Releases", "Settings"])
  // A server that publishes no releases has its updates under Settings.
  expect(pagesFor("operations", []).map((page) => page.title)).not.toContain("Releases")
  // Every server records the errors it showed; Analytics reads what the operator connected.
  expect(pagesFor("admin", ["own_accounts"]).map((page) => page.title)).toContain("Errors")
  expect(pagesFor("admin", ["own_accounts"]).map((page) => page.title)).not.toContain("Analytics")
  expect(pagesFor("admin", ["analytics"]).map((page) => page.title)).toContain("Analytics")
  expect(navigationFor("admin", ["own_accounts"]).map((group) => group.label)).toContain("People")
  expect(seen("support")).toEqual(["Overview", "Errors", "Users", "Teams", "Machines", "Settings"])
  expect(seen("billing")).toEqual(["Overview", "Errors", "Users", "Teams", "Machines", "Settings"])
})

test("menu and command search rename Abuse to Blocked addresses on self-hosted only", () => {
  const cloud = ["billing", "status_page", "releases", "error_tracker", "analytics"]
  const selfhost = ["own_accounts", "mail", "server_storage", "personal_bucket"]
  for (const role of ["admin", "operations"] as const) {
    expect(pagesFor(role, cloud).find((p) => p.href === "/abuse")?.title).toBe("Abuse")
    expect(matchingPages(role, cloud, "abuse").map((p) => p.href)).toEqual(["/abuse"])
    expect(matchingPages(role, cloud, "blocked")).toEqual([])

    expect(pagesFor(role, selfhost).find((p) => p.href === "/abuse")?.title).toBe("Blocked addresses")
    expect(pagesFor(role, selfhost).map((p) => p.title)).not.toContain("Abuse")
    expect(matchingPages(role, selfhost, "abuse")).toEqual([])
    expect(matchingPages(role, selfhost, "blocked").map((p) => ({ href: p.href, title: p.title }))).toEqual([
      { href: "/abuse", title: "Blocked addresses" },
    ])
  }
  expect(matchingPages("support", selfhost, "blocked")).toEqual([])
  expect(matchingPages("billing", selfhost, "blocked")).toEqual([])
})
