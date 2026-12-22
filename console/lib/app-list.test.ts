import { afterEach, describe, expect, test } from "bun:test"
import { sampleFor } from "@/lib/api-sample"
import { appListQuery } from "@/lib/app-list"
import { machineListQuery } from "@/lib/machine-list"

const realFetch = globalThis.fetch
afterEach(() => {
  globalThis.fetch = realFetch
})

describe("app list", () => {
  test("asks GET /v1/apps with the search text and the server's page size, and reads its items and total", async () => {
    const asked: URL[] = []
    globalThis.fetch = (async (input: string) => {
      asked.push(new URL(input, "http://console.test"))
      return Response.json({ data: sampleFor("GET /v1/apps", { items: [{ id: "app_1", label: "Pixel", platform: "android", online: true, last_seen_at: null, signed_in_at: "2026-12-01T00:00:00Z", waiting_files: 0, waiting_bytes: 0, waiting_on: [], capabilities: ["file_receive"] }], total: 120 }) })
    }) as unknown as typeof fetch
    const page = await appListQuery("personal", "pix").queryFn!({ signal: new AbortController().signal } as never)
    expect(asked.map((url) => url.pathname.replace(/^\/api/, ""))).toEqual(["/v1/apps"])
    expect(asked[0].searchParams.get("q")).toBe("pix")
    expect(asked[0].searchParams.get("limit")).toBe("50")
    expect(page.total).toBe(120)
    expect(page.items.map((app) => app.id)).toEqual(["app_1"])
  })

  test("no search sends no q; searches are cached apart, and apart from the machine lists", () => {
    globalThis.fetch = (async (input: string) => {
      expect(new URL(input, "http://console.test").searchParams.has("q")).toBe(false)
      return Response.json({ data: sampleFor("GET /v1/apps", { items: [], total: 0 }) })
    }) as unknown as typeof fetch
    void appListQuery("personal", "").queryFn!({ signal: new AbortController().signal } as never)
    const keys = [
      appListQuery("personal", "").queryKey,
      appListQuery("personal", "tv").queryKey,
      machineListQuery("personal", "", {}, 1, "direct").queryKey,
    ].map((key) => JSON.stringify(key))
    expect(new Set(keys).size).toBe(3)
  })

  test("the list is polled so an app opening or closing shows within 3 s", () => {
    expect(appListQuery("personal", "").refetchInterval).toBe(3_000)
  })
})
