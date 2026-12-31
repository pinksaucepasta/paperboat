import { expect, test } from "bun:test"
import { keepPage } from "@/lib/keep-page"

test("leaving the page asks while any work is held, and no longer", () => {
  const page = new EventTarget()
  const before = globalThis.window
  globalThis.window = page as never
  const asks = () => !page.dispatchEvent(new Event("beforeunload", { cancelable: true }))
  try {
    const upload = keepPage()
    const download = keepPage()
    expect(asks()).toBe(true)
    upload()
    upload()
    expect(asks()).toBe(true)
    download()
    expect(asks()).toBe(false)
  } finally {
    globalThis.window = before
  }
})
