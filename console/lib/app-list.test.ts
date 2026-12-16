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
      return Response.json({ data: sampleFor("GET /v1/apps", { items: [{ id: "app_1", label: "Pixel", online: true, last_seen_at: null }], total: 120 }) })
    }) as unknown as typeof fetch
    const page = await appListQuery("personal", "pix", 1, true).queryFn!({ signal: new AbortController().signal } as never)
    expect(asked.map((url) => url.pathname.replace(/^\/api/, ""))).toEqual(["/v1/apps"])
    expect(asked[0].searchParams.get("q")).toBe("pix")
    expect(asked[0].searchParams.get("limit")).toBe("50")
    expect(page.total).toBe(120)
    expect(page.items.map((app) => app.id)).toEqual(["app_1"])
  })

  test("no search sends no q; pages and searches are cached apart, and apart from the machine lists", () => {
    globalThis.fetch = (async (input: string) => {
      expect(new URL(input, "http://console.test").searchParams.has("q")).toBe(false)
      return Response.json({ data: sampleFor("GET /v1/apps", { items: [], total: 0 }) })
    }) as unknown as typeof fetch
    void appListQuery("personal", "", 1, false).queryFn!({ signal: new AbortController().signal } as never)
    const keys = [
      appListQuery("personal", "", 1, false).queryKey,
      appListQuery("personal", "", 2, false).queryKey,
      appListQuery("personal", "tv", 1, false).queryKey,
      machineListQuery("personal", "", {}, 1, "direct").queryKey,
    ].map((key) => JSON.stringify(key))
    expect(new Set(keys).size).toBe(4)
  })

  test("the list is polled only while its tab is on screen; behind another tab it is fetched once", () => {
    expect(appListQuery("personal", "", 1, true).refetchInterval).toBe(3_000)
    expect(appListQuery("personal", "", 1, false).refetchInterval).toBe(false)
    // One cache entry either way: switching tabs starts polling the page already loaded.
    expect(appListQuery("personal", "", 1, true).queryKey).toEqual(appListQuery("personal", "", 1, false).queryKey)
  })
})
