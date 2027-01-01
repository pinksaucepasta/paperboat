import { beforeAll, expect, test } from "bun:test"

const { NextRequest } = await import("next/server")
const { proxy } = await import("@/proxy")

const ask = (path: string, cookie = "") =>
  proxy(new NextRequest(`https://admin.example.test${path}`, { headers: { cookie } }))
const passedOn = (response: Response) => response.headers.get("x-middleware-next") === "1"
const policy = (response: Response) => response.headers.get("content-security-policy") ?? ""

beforeAll(() => {
  process.env.ADMIN_ORIGIN = "https://admin.example.test"
})

test("what signed-out visitors need is open", () => {
  for (const path of [
    "/api/v1/operator/me",
    "/api/status/incidents",
    "/login",
    "/link",
    "/settings/github",
    "/icon.svg",
    "/runtime-config.js",
    "/third-party-notices.txt",
  ])
    expect([path, passedOn(ask(path))]).toEqual([path, true])
})

test("everything else sends a visitor without a session to sign-in", () => {
  for (const path of ["/", "/users", "/settings", "/settings/github/x", "/links", "/patterns/x", "/api"]) {
    const response = ask(path)
    const returnTo = path === "/" ? "" : `?return_to=${encodeURIComponent(path)}`
    expect([path, response.headers.get("location")]).toEqual([path, `https://admin.example.test/login${returnTo}`])
    expect(policy(response)).toContain("frame-ancestors 'none'")
  }
})

test("a session passes, and only the GitHub page may send a form elsewhere", () => {
  const session = "pb-operator-session=x"
  const users = ask("/users?page=2", session)
  expect(passedOn(users)).toBe(true)
  expect(users.headers.get("x-middleware-request-x-pb-path")).toBe("/users?page=2")
  expect(policy(users)).toContain("form-action 'self'")
  expect(policy(ask("/settings/github", session))).toContain("form-action https:")
})
