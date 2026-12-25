import { afterEach, expect, test } from "bun:test"
import { hideToken, readToken } from "@/lib/link-token"

const real = globalThis.window
afterEach(() => void Object.assign(globalThis, { window: real }))

test("a link's token leaves the address at once and is still known afterwards; another link replaces it", () => {
  const location = { pathname: "/link", hash: "" }
  const kept: string[] = []
  const history = {
    replaceState: (_: unknown, __: string, to: string) => {
      kept.push(to)
      location.hash = ""
    },
  }
  Object.assign(globalThis, { window: { location, history } })
  expect(readToken()).toBe("")
  hideToken()
  expect(kept).toEqual([])

  location.hash = "#token=first"
  expect(readToken()).toBe("first")
  hideToken()
  expect(kept).toEqual(["/link"])
  expect(readToken()).toBe("first")

  location.hash = "#token=second"
  expect(readToken()).toBe("second")
})
