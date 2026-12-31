import { expect, test } from "bun:test"
import { pageIn, startOfPage } from "@/lib/paging"

test("an address has one cursor and the page's number, however deep the page is", () => {
  const at = (query: string) => pageIn(new URLSearchParams(query))
  expect(at("q=a")).toEqual({ page: 1 })
  expect(at("page=9")).toEqual({ page: 1 })
  expect(at("after=c300&page=301")).toEqual({ page: 301, cursor: "c300" })
  // An address someone cut or changed by hand still opens its cursor's page.
  for (const page of ["", "&page=0", "&page=x", "&page=1.5"])
    expect(at(`after=c1${page}`)).toEqual({ page: 2, cursor: "c1" })
})

test("the start of a page nobody passed is counted from the first one", async () => {
  const asked: (string | undefined)[] = []
  const read = async (cursor?: string) => {
    asked.push(cursor)
    const next = Number(cursor ?? 0) + 1
    return next < 5 ? { next_cursor: String(next) } : {}
  }
  expect(await startOfPage(4, read)).toBe("3")
  expect(asked).toEqual([undefined, "1", "2"])
  expect(await startOfPage(9, read)).toBeUndefined()
})
