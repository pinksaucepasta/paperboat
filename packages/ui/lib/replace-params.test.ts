import { afterEach, expect, test } from "bun:test"
import { replaceParams } from "@/lib/replace-params"

const real = globalThis.window
afterEach(() => void Object.assign(globalThis, { window: real }))

test("one parameter changes; the others and the # stay", () => {
  let shown = ""
  const history = { replaceState: (_: unknown, __: string, to: URL) => (shown = String(to)) }
  Object.assign(globalThis, { window: { location: { href: "https://app.example.test/x?q=a&page=2#top" }, history } })
  replaceParams((params) => params.delete("page"))
  expect(shown).toBe("https://app.example.test/x?q=a#top")
})
