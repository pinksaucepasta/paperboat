import { beforeAll, expect, mock, test } from "bun:test"

mock.module("server-only", () => ({}))
process.env.WORKOS_REDIRECT_URI = "https://console.example.test/auth/callback"
const { NextRequest } = await import("next/server")
const { proxy, config } = await import("@/proxy")

const ask = (path: string, headers: Record<string, string> = {}) =>
  proxy(new NextRequest(`https://console.example.test${path}`, { headers }))
const passedOn = (response: Response) => response.headers.get("x-middleware-next") === "1"

beforeAll(() => {
  process.env.WORKOS_REDIRECT_URI = "https://console.example.test/auth/callback"
})

test("what signed-out visitors need is open", () => {
  for (const path of [
    "/auth/sign-in",
    "/auth/callback?code=x",
    "/login",
    "/login/failed",
    "/login/team",
    "/setup",
    "/link",
    "/r/rsh_1",
    "/terminal/wasm_exec.js",
    "/environment-vault/worker.js",
    "/icon.svg",
    "/runtime-config.js",
    "/third-party-notices.txt",
    "/third-party-notices-go.txt",
  ])
    expect([path, passedOn(ask(path))]).toEqual([path, true])
})

test("everything else sends a visitor without a session to sign-in", () => {
  for (const path of ["/", "/terminals", "/recordings/rec_1", "/setup/x", "/links", "/access-login", "/api"]) {
    const response = ask(path)
    const returnTo = path === "/" ? "" : `?return_to=${encodeURIComponent(path)}`
    expect([path, response.headers.get("location")]).toEqual([
      path,
      `https://console.example.test/auth/sign-in${returnTo}`,
    ])
  }
  const fetched = ask("/terminals", { "sec-fetch-mode": "cors" })
  expect(fetched.status).toBe(401)
  expect(fetched.headers.get("cache-control")).toBe("no-store")
})

test("a session passes with the page's address", () => {
  for (const name of ["__Host-pb-session", "pb-dev-session"]) {
    const response = ask("/logs?q=a", { cookie: `${name}=x` })
    expect(passedOn(response)).toBe(true)
    expect(response.headers.get("x-middleware-request-x-pb-path")).toBe("/logs?q=a")
  }
})

test("the proxy never sees the API's request bodies", () => {
  const matcher = new RegExp(`^${config.matcher[0]}$`)
  expect(matcher.test("/api/v1/files")).toBe(false)
  expect(matcher.test("/_next/static/x.js")).toBe(false)
  expect(matcher.test("/terminals")).toBe(true)
})
