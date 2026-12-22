import { afterEach, describe, expect, test } from "bun:test"
import { sampleFor } from "@/lib/api-sample"
import { parseQuery } from "@/lib/machine-filter"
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
      await machineListQuery("personal", "web", { status: "online" }, 1, source).queryFn!({ signal: new AbortController().signal } as never)
    }
    expect(asked.map((url) => url.searchParams.get("source"))).toEqual(["direct", "recipe", null])
    expect(asked.every((url) => url.searchParams.get("q") === "web" && url.searchParams.get("state") === "online")).toBe(true)
  })

  test("a tab's pages are cached apart from the other tab's and from the whole list", () => {
    const keys = [undefined, "direct", "recipe"].map((source) =>
      JSON.stringify(machineListQuery("personal", "", {}, 1, source as "direct" | undefined).queryKey),
    )
    expect(new Set(keys).size).toBe(3)
  })

  test("asking for phones asks the server for no machines: they are the apps listed beside them", async () => {
    globalThis.fetch = (() => { throw new Error("asked") }) as unknown as typeof fetch
    expect(await machineListQuery("personal", "", parseQuery("os:phone").filters, 1, "direct").queryFn!({ signal: new AbortController().signal } as never)).toEqual({ items: [], total: 0, page: 1 })
  })
})
