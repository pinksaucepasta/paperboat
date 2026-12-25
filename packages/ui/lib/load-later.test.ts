import { afterEach, expect, test } from "bun:test"
import { loadAhead, orReload } from "./load-later"

const real = { window: globalThis.window, sessionStorage: globalThis.sessionStorage }
afterEach(() => void Object.assign(globalThis, real))

function browser(storage?: Partial<Storage>) {
  const kept = new Map<string, string>()
  let reloads = 0
  Object.assign(globalThis, {
    window: { location: { reload: () => reloads++ } },
    sessionStorage: storage ?? {
      getItem: (k: string) => kept.get(k) ?? null,
      setItem: (k: string, v: string) => kept.set(k, v),
    },
  })
  return () => reloads
}
const gone = () => Promise.reject(new Error("file gone"))

test("a part whose file is gone reloads the page once, then says so", async () => {
  const reloads = browser()
  expect(await Promise.race([orReload(gone)(), Bun.sleep(5).then(() => "waits")])).toBe("waits")
  expect(reloads()).toBe(1)
  await expect(orReload(gone)()).rejects.toThrow("file gone")
  expect(reloads()).toBe(1)
})

test("what the reload would lose is put away first; when that fails the page stays", async () => {
  const reloads = browser()
  const full = () => {
    throw new Error("no room")
  }
  await expect(orReload(gone, full)()).rejects.toThrow("no room")
  expect(reloads()).toBe(0)

  const later = browser()
  let before = -1
  void orReload(gone, () => (before = later()))()
  await Bun.sleep(1)
  expect([before, later()]).toEqual([0, 1])
})

test("without storage it never reloads, so it cannot loop", async () => {
  const reloads = browser({
    getItem: () => {
      throw new Error("blocked")
    },
  })
  await expect(orReload(gone)()).rejects.toThrow("file gone")
  expect(reloads()).toBe(0)
})

test("offline it never reloads: the page would be lost", async () => {
  const reloads = browser()
  const online = Object.getOwnPropertyDescriptor(navigator, "onLine")
  Object.defineProperty(navigator, "onLine", { value: false, configurable: true })
  try {
    await expect(orReload(gone)()).rejects.toThrow("file gone")
  } finally {
    if (online) Object.defineProperty(navigator, "onLine", online)
    else Reflect.deleteProperty(navigator, "onLine")
  }
  expect(reloads()).toBe(0)
})

test("a part that loads is passed on, and a failed fetch ahead is quiet", async () => {
  const reloads = browser()
  expect(await orReload(() => Promise.resolve("part"))()).toBe("part")
  loadAhead(gone)
  await Bun.sleep(1)
  expect(reloads()).toBe(0)
})
