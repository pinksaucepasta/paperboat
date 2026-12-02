import { afterEach, describe, expect, mock, test } from "bun:test"

mock.module("server-only", () => ({}))
process.env.PAPERBOAT_SERVER_URL = "http://control.example.test"
const SITE = "https://site.example.test/"
process.env.PAPERBOAT_SITE_URL = SITE
const { selfExternal } = await import("@/lib/server/self-external")

const realFetch = globalThis.fetch
afterEach(() => {
  globalThis.fetch = realFetch
  process.env.PAPERBOAT_SITE_URL = SITE
})

const ask = (origin?: string, cookie: string | null = "__Host-pb-session=s") => {
  const headers = new Headers()
  if (origin !== undefined) headers.set("origin", origin)
  if (cookie) headers.set("cookie", cookie)
  return selfExternal(new Request("http://console.example.test/api/self/external", { headers }))
}
let calls = 0
const upstream = (answer: () => Promise<Response>) => {
  calls = 0
  globalThis.fetch = (async (input: string | URL, init?: RequestInit) => {
    calls++
    expect(String(input)).toBe("http://control.example.test/v1/me")
    expect(new Headers(init?.headers).get("cookie")).toBe("__Host-pb-session=s")
    return answer()
  }) as typeof fetch
}
const forbidden = async (response: Response) => {
  expect(response.status).toBe(403)
  expect(response.headers.get("access-control-allow-origin")).toBeNull()
  expect(response.headers.get("vary")).toBe("Origin")
}

describe("self/external", () => {
  test("refused origins get 403 with Vary: Origin and no CORS headers", async () => {
    upstream(async () => Response.json({}))
    for (const origin of [
      undefined,
      "null",
      "https://evil.example.test",
      "https://SITE.example.test.evil",
      "https://site.example.test:8443",
      "http://site.example.test",
      "https://site.example.test/",
      "https://site.example.test/x",
    ]) await forbidden(await ask(origin))
    expect(calls).toBe(0)
  })
  test("unset, malformed and non-http site URLs refuse everyone, including Origin: null", async () => {
    upstream(async () => Response.json({}))
    for (const site of [undefined, "not a url", "data:text/html,x", "javascript:alert(1)"]) {
      if (site === undefined) delete process.env.PAPERBOAT_SITE_URL
      else process.env.PAPERBOAT_SITE_URL = site
      await forbidden(await ask("null"))
      await forbidden(await ask("https://site.example.test"))
    }
    expect(calls).toBe(0)
  })
  test("the site with a valid session gets signed_in true, exact CORS headers and the renewed cookie", async () => {
    const renewed = "__Host-pb-session=new; Path=/; Secure; HttpOnly; SameSite=Lax"
    upstream(async () => Response.json({ data: { email: "a@example.test" } }, { headers: { "set-cookie": renewed } }))
    const response = await ask("https://site.example.test")
    expect(await response.json()).toEqual({ signed_in: true })
    expect(response.headers.get("access-control-allow-origin")).toBe("https://site.example.test")
    expect(response.headers.get("access-control-allow-credentials")).toBe("true")
    expect(response.headers.get("vary")).toBe("Origin")
    expect(response.headers.get("cache-control")).toBe("no-store")
    expect(response.headers.getSetCookie()).toEqual([renewed])
  })
  test("no cookie is signed_in false without asking upstream", async () => {
    upstream(async () => Response.json({}))
    expect(await (await ask("https://site.example.test", null)).json()).toEqual({ signed_in: false })
    expect(calls).toBe(0)
  })
  test("upstream 401, 403, 5xx and failure are signed_in false", async () => {
    for (const status of [401, 403, 500, 503]) {
      upstream(async () => new Response(null, { status }))
      expect(await (await ask("https://site.example.test")).json()).toEqual({ signed_in: false })
    }
    upstream(async () => Promise.reject(new Error("down")))
    expect(await (await ask("https://site.example.test")).json()).toEqual({ signed_in: false })
  })
})
