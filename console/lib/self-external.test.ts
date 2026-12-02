import { afterEach, describe, expect, mock, test } from "bun:test"

mock.module("server-only", () => ({}))
process.env.PAPERBOAT_SERVER_URL = "http://control.example.test"
process.env.PAPERBOAT_SITE_URL = "https://site.example.test/"
const { selfExternal } = await import("@/lib/server/self-external")

const realFetch = globalThis.fetch
afterEach(() => {
  globalThis.fetch = realFetch
})

const ask = (origin: string) =>
  selfExternal(new Request("http://console.example.test/api/self/external", { headers: { origin, cookie: "__Host-pb-session=s" } }))
const upstream = (answer: () => Promise<Response>) => {
  globalThis.fetch = (async (input: string | URL, init?: RequestInit) => {
    expect(String(input)).toBe("http://control.example.test/v1/me")
    expect(new Headers(init?.headers).get("cookie")).toBe("__Host-pb-session=s")
    return answer()
  }) as typeof fetch
}

describe("self/external", () => {
  test("another origin gets 403 and no CORS headers", async () => {
    upstream(async () => Response.json({}))
    const response = await ask("https://evil.example.test")
    expect(response.status).toBe(403)
    expect(response.headers.get("access-control-allow-origin")).toBeNull()
  })
  test("the site with a valid session gets signed_in true and exact CORS headers", async () => {
    upstream(async () => Response.json({ data: { email: "a@example.test" } }, { headers: { "set-cookie": "x=1" } }))
    const response = await ask("https://site.example.test")
    expect(await response.json()).toEqual({ signed_in: true })
    expect(response.headers.get("access-control-allow-origin")).toBe("https://site.example.test")
    expect(response.headers.get("access-control-allow-credentials")).toBe("true")
    expect(response.headers.get("vary")).toBe("Origin")
    expect(response.headers.get("cache-control")).toBe("no-store")
    expect(response.headers.get("set-cookie")).toBeNull()
  })
  test("an upstream 401 is signed_in false", async () => {
    upstream(async () => new Response(null, { status: 401 }))
    expect(await (await ask("https://site.example.test")).json()).toEqual({ signed_in: false })
  })
  test("an upstream failure is signed_in false", async () => {
    upstream(async () => Promise.reject(new Error("down")))
    expect(await (await ask("https://site.example.test")).json()).toEqual({ signed_in: false })
  })
})
