import { afterEach, describe, expect, test } from "bun:test"
import { QueryClient } from "@tanstack/react-query"
import { sampleFor } from "@/lib/api-sample"
import { filterKeys, parseQuery } from "@/lib/machine-filter"
import { machineListQuery } from "@/lib/machine-list"

const realFetch = globalThis.fetch
afterEach(() => {
  globalThis.fetch = realFetch
})

describe("machine list tabs", () => {
  test("each tab asks the server for its own source; the unfiltered list (palette, picker) sends none", async () => {
    const asked: URL[] = []
    globalThis.fetch = (async (input: string) => {
      asked.push(new URL(input, "http://console.test"))
      return Response.json({ data: sampleFor("GET /v1/machines", { items: [], total: 0 }) })
    }) as unknown as typeof fetch
    for (const source of ["direct", "recipe", undefined] as const) {
      await machineListQuery("personal", "web", { status: "online" }, 1, source).queryFn!({
        signal: new AbortController().signal,
        client: new QueryClient(),
        queryKey: [],
      } as never)
    }
    expect(asked.map((url) => url.searchParams.get("source"))).toEqual(["direct", "recipe", null])
    expect(
      asked.every((url) => url.searchParams.get("q") === "web" && url.searchParams.get("state") === "online"),
    ).toBe(true)
  })

  test("a tab's pages are cached apart from the other tab's and from the whole list", () => {
    const keys = [undefined, "direct", "recipe"].map((source) =>
      JSON.stringify(machineListQuery("personal", "", {}, 1, source as "direct" | undefined).queryKey),
    )
    expect(new Set(keys).size).toBe(3)
  })

  test("the Phone choice asks the server for its phones, as any other system", async () => {
    let asked: URL | undefined
    globalThis.fetch = (async (input: string) => {
      asked = new URL(input, "http://console.test")
      return Response.json({ data: sampleFor("GET /v1/machines", { items: [], total: 0 }) })
    }) as unknown as typeof fetch
    await machineListQuery("personal", "", parseQuery("os:android").filters, 1, "direct").queryFn!({
      signal: new AbortController().signal,
      client: new QueryClient(),
      queryKey: [],
    } as never)
    expect(filterKeys.os.options.android).toBe("Phone")
    expect(asked?.searchParams.get("platform")).toBe("android")
  })
})
