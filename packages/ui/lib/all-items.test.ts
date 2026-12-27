import { expect, test } from "bun:test"
import { allItems } from "./all-items"

const rows = Array.from({ length: 1201 }, (_, index) => index)

test("reads past any one page by cursor and by offset", async () => {
  const byCursor = await allItems<number>(async (at) => {
    const from = Number(at.cursor ?? 0)
    const next = from + Number(at.limit)
    return { items: rows.slice(from, next), next_cursor: next < rows.length ? String(next) : undefined }
  })
  const byOffset = await allItems<number>(async (at) => {
    const from = Number(at.offset ?? 0)
    const next = from + Number(at.limit)
    return { items: rows.slice(from, next), pagination: { next_offset: next < rows.length ? next : null } }
  })
  expect(byCursor).toEqual(rows)
  expect(byOffset).toEqual(rows)
})

test("fails instead of cutting a list that does not move on", async () => {
  await expect(allItems(async () => ({ items: [1], next_cursor: "same" }))).rejects.toThrow()
  await expect(allItems(async () => ({ items: [], next_cursor: "next" }))).rejects.toThrow()
})
