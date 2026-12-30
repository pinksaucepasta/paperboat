import { afterEach, expect, test } from "bun:test"
import { ApiError, api, checkOperatorOnRefusal, operatorQuery, pollInterval, post } from "@/lib/api"

/** The ApiError a request is expected to fail with. */
const failure = (request: Promise<unknown>) =>
  request.then(
    () => {
      throw new Error("expected the request to fail")
    },
    (e: unknown) => e as ApiError,
  )

const reference = "support_0b7c3a52-9d1e-4c8a-8f2b-3e5d7a9c1b64"
const header = "support_11111111-2222-4333-8444-555555555555"
const realFetch = globalThis.fetch
afterEach(() => {
  globalThis.fetch = realFetch
})

function answer(status: number, body: unknown, headers: Record<string, string> = {}) {
  globalThis.fetch = (async () => new Response(JSON.stringify(body), { status, headers })) as unknown as typeof fetch
}

test("an error carries the support reference from the envelope", async () => {
  answer(503, {
    error: { code: "operator_unavailable", message: "Unavailable.", request_id: "req_1", support_reference: reference },
  })
  const error = await failure(api("/v1/admin/overview"))
  expect(error).toBeInstanceOf(ApiError)
  expect(error.status).toBe(503)
  expect(error.code).toBe("operator_unavailable")
  expect(error.reference).toBe(reference)
})

test("an error without an envelope still carries the response header reference", async () => {
  globalThis.fetch = (async () =>
    new Response("<html>bad gateway</html>", {
      status: 502,
      headers: { "support-reference": header },
    })) as unknown as typeof fetch
  const error = await failure(api("/v1/admin/overview"))
  expect(error.status).toBe(502)
  expect(error.reference).toBe(header)
})

test("success returns the data member", async () => {
  answer(200, { data: { total: 3 } })
  expect(await api<{ total: number }>("/v1/admin/accounts")).toEqual({ total: 3 })
})

test("a request that never arrives is a network error the page can retry", async () => {
  globalThis.fetch = (async () => {
    throw new TypeError("Failed to fetch")
  }) as unknown as typeof fetch
  const error = await failure(api("/v1/admin/overview"))
  expect(error.code).toBe("network")
})

test("sign-in failures keep their reference", async () => {
  answer(401, {
    error: { code: "invalid_credentials", message: "Operator sign-in failed.", support_reference: reference },
  })
  const error = await failure(post("/v1/operator/login", { email: "a", password: "b" }))
  expect(error.status).toBe(401)
  expect(error.reference).toBe(reference)
})

test("only a support reference is shown as one: a request id or any other text is dropped", async () => {
  answer(
    503,
    { error: { code: "x", request_id: "req_1", support_reference: "contact-admin.example" } },
    { "request-id": "req_header" },
  )
  expect((await failure(api("/v1/admin/overview"))).reference).toBeUndefined()
  answer(409, { error: { code: "x", request_id: "req_1" } }, { "support-reference": "support_abc" })
  expect((await failure(post("/v1/admin/x"))).reference).toBeUndefined()
  globalThis.fetch = (async () =>
    new Response("<html>", { status: 502, headers: { "request-id": "req_header" } })) as unknown as typeof fetch
  expect((await failure(api("/v1/admin/overview"))).reference).toBeUndefined()
})

test("the server's support-reference header beats the body's request id", async () => {
  answer(503, { error: { code: "x", request_id: "req_1" } }, { "support-reference": header })
  expect((await failure(api("/v1/admin/overview"))).reference).toBe(header)
  answer(409, { error: { code: "x", request_id: "req_1" } }, { "support-reference": header })
  expect((await failure(post("/v1/admin/x"))).reference).toBe(header)
})

test("a success the panel cannot read is an error with the server's reference", async () => {
  globalThis.fetch = (async () =>
    new Response("<html>", { status: 200, headers: { "support-reference": header } })) as unknown as typeof fetch
  const error = await failure(api("/v1/admin/overview"))
  expect(error.code).toBe("invalid_response")
  expect(error.reference).toBe(header)
})

test("polling stops on 401 and 403 but continues on other errors", () => {
  const interval = pollInterval<number>(30_000)
  expect(interval({ state: { data: undefined, error: new ApiError(401, "unauthenticated", "Sign in.") } })).toBe(false)
  expect(interval({ state: { data: undefined, error: new ApiError(403, "forbidden", "Forbidden.") } })).toBe(false)
  expect(interval({ state: { data: undefined, error: new ApiError(503, "unavailable", "Down.") } })).toBe(30_000)
  expect(interval({ state: { data: 1, error: null } })).toBe(30_000)
  const dynamic = pollInterval<number>((n) => (n ? 60_000 : 10_000))
  expect(dynamic({ state: { data: 1, error: null } })).toBe(60_000)
  expect(dynamic({ state: { data: 1, error: new ApiError(403, "forbidden", "Forbidden.") } })).toBe(false)
})

test("auth refusals on admin paths re-check the operator session, except /v1/operator/me itself", () => {
  const invalidated: unknown[] = []
  const client = {
    invalidateQueries: (filters: { queryKey: readonly unknown[] }) => invalidated.push(filters.queryKey),
  }
  checkOperatorOnRefusal(client, "/v1/admin/overview", new ApiError(403, "forbidden", "Forbidden."))
  checkOperatorOnRefusal(client, "/v1/admin/overview", new ApiError(401, "unauthenticated", "Sign in."))
  checkOperatorOnRefusal(client, "/v1/admin/overview", new ApiError(503, "unavailable", "Down."))
  checkOperatorOnRefusal(client, operatorQuery.path, new ApiError(401, "unauthenticated", "Sign in."))
  expect(invalidated).toEqual([operatorQuery.key, operatorQuery.key])
})
