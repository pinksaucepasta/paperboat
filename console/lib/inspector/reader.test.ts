import { expect, test } from "bun:test"
import { InspectorError } from "@/lib/inspector/channel"
import type { Capture, Page } from "@/lib/inspector/feed"
import { CaptureReader } from "@/lib/inspector/reader"

const page = (ids: string[], next_cursor = "") =>
  ({ records: ids.map((id) => ({ id }) as Capture), next_cursor }) as Page
const refused = (code: string) => () => Promise.reject(new InspectorError(400, code, code))

function reading(kept: string[] = []) {
  let shown = kept
  let said = ""
  const reader = new CaptureReader(
    (records) => (shown = [...records.keys()]),
    (refusal) => (said = refusal),
    new Map(page(kept).records.map((record) => [record.id, record])),
  )
  const poll = (list: (cursor: string) => Promise<Page>) =>
    reader.poll(
      list,
      () => false,
      () => {},
    )
  return { reader, poll, shown: () => shown, said: () => said }
}

test("a page asked for before Clear doesn’t bring its requests back", async () => {
  const { reader, poll, shown } = reading()
  await poll(async () => page(["a"]))
  let answer = (_: Page) => {}
  const inFlight = poll(() => new Promise((resolve) => (answer = resolve)))
  reader.clear()
  answer(page(["b"], "b"))
  await inFlight
  expect(shown()).toEqual([])
  const cursors: string[] = []
  await poll(async (cursor) => {
    cursors.push(cursor)
    return page(["c"])
  })
  expect(cursors).toEqual([""])
  expect(shown()).toEqual(["c"])
})

test("rows the machine no longer has go, once all of its list was read", async () => {
  const { poll, shown } = reading()
  await poll(async () => page(["a", "b", "c"]))
  await poll(refused("invalid_inspector_request"))
  expect(shown()).toEqual(["a", "b", "c"])
  await poll(async (cursor) => (cursor ? page(["d"]) : page(["b"], "b")))
  expect(shown()).toEqual(["b", "d"])
  await poll(async () => page([]))
  expect(shown()).toEqual(["b", "d"])
  await poll(refused("inspector_not_enabled"))
  expect(shown()).toEqual([])
})

test("a list kept from an earlier visit loses the rows the machine no longer has", async () => {
  const none = reading(["a", "b"])
  await none.poll(refused("not_connected"))
  expect(none.shown()).toEqual(["a", "b"])
  await none.poll(async () => page([]))
  expect(none.shown()).toEqual([])
  const some = reading(["a", "b"])
  await some.poll(async (cursor) => (cursor ? page(["c"]) : page(["b"], "b")))
  expect(some.shown()).toEqual(["b", "c"])
})

test("a lost connection keeps the rows", async () => {
  const { poll, shown } = reading()
  await poll(async () => page(["a"]))
  await poll(refused("not_connected"))
  await poll(async () => page([]))
  expect(shown()).toEqual(["a"])
})

test("a refusal is said once it lasts, and goes when a read works", async () => {
  const { poll, said } = reading()
  const stale = refused("inspector_authority_stale")
  await poll(stale)
  expect(said()).toBe("")
  await poll(async () => page([]))
  await poll(stale)
  await poll(stale)
  expect(said()).toBe("")
  await poll(stale)
  expect(said()).toBe("inspector_authority_stale")
  await poll(async () => page([]))
  expect(said()).toBe("")
})
