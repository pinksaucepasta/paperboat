import { expect, test } from "bun:test"
import { createVersionTracker, isPageBusy, readVersionState, STORAGE_KEY } from "./app-version"
import { keepPage } from "./keep-page"

function memoryStorage() {
  const map = new Map<string, string>()
  return {
    getItem: (key: string) => map.get(key) ?? null,
    setItem: (key: string, value: string) => void map.set(key, value),
  }
}

function makeHarness(initial: {
  current: string
  busy?: boolean
  online?: boolean
  storage?: Pick<Storage, "getItem" | "setItem">
}) {
  let current = initial.current
  let busy = initial.busy ?? false
  let online = initial.online ?? true
  let reloads = 0
  const storage = initial.storage ?? memoryStorage()
  const tracker = createVersionTracker({
    current: () => current,
    storage: () => storage,
    online: () => online,
    busy: () => busy,
    reload: () => void reloads++,
  })
  tracker.init()
  return {
    tracker,
    storage,
    reloads: () => reloads,
    setBusy: (next: boolean) => (busy = next),
    setOnline: (next: boolean) => (online = next),
    reboot(next: string) {
      current = next
      const rebooted = createVersionTracker({
        current: () => current,
        storage: () => storage,
        online: () => online,
        busy: () => busy,
        reload: () => void reloads++,
      })
      rebooted.init()
      return rebooted
    },
  }
}

test("idle tab reloads once for a new version and passes a custom navigation when given", () => {
  const h = makeHarness({ current: "build-a" })
  h.tracker.note("build-a")
  expect(h.tracker.apply()).toBe(false)

  h.tracker.note("build-b")
  let navigated = 0
  expect(h.tracker.apply(() => void navigated++)).toBe(true)
  expect(navigated).toBe(1)
  expect(h.reloads()).toBe(0)
  // Second apply without a newer build does nothing.
  expect(h.tracker.apply()).toBe(false)
})

test("busy tab holds off reloading until idle", () => {
  const h = makeHarness({ current: "build-a", busy: true })
  h.tracker.note("build-b")
  expect(h.tracker.apply()).toBe(false)
  expect(h.reloads()).toBe(0)
  expect(h.tracker.pendingBuild()).toBe("build-b")

  h.setBusy(false)
  expect(h.tracker.apply()).toBe(true)
  expect(h.reloads()).toBe(1)
})

test("offline tab does not reload until back online", () => {
  const h = makeHarness({ current: "build-a", online: false })
  h.tracker.note("build-b")
  expect(h.tracker.apply()).toBe(false)
  expect(h.reloads()).toBe(0)

  h.setOnline(true)
  expect(h.tracker.apply()).toBe(true)
  expect(h.reloads()).toBe(1)
})

test("a/b overlap: if reload lands back on the old build, it never reloads in a circle for the same target", () => {
  const h = makeHarness({ current: "build-a" })
  h.tracker.note("build-b")
  expect(h.tracker.apply()).toBe(true)
  expect(h.reloads()).toBe(1)

  // The load balancer sent the reload back to slot a.
  const same = h.reboot("build-a")
  same.note("build-b")
  expect(same.apply()).toBe(false)
  expect(h.reloads()).toBe(1)
  expect(readVersionState(h.storage)?.older).toEqual([])
  expect(readVersionState(h.storage)?.tried).toEqual(["build-b"])

  // A later deploy to build-c still reloads once.
  same.note("build-c")
  expect(same.apply()).toBe(true)
  expect(h.reloads()).toBe(2)
})

test("never reloads back to an older build this tab already ran", () => {
  const h = makeHarness({ current: "build-a" })
  h.tracker.note("build-b")
  expect(h.tracker.apply()).toBe(true)

  // Reload landed on build-b; build-a is now recorded as older.
  const next = h.reboot("build-b")
  expect(readVersionState(h.storage)?.older).toEqual(["build-a"])

  // During a/b drain, an API answer comes back from build-a.
  next.note("build-a")
  expect(next.apply()).toBe(false)
  expect(next.pendingBuild()).toBeUndefined()
  expect(h.reloads()).toBe(1)
})

test("an older or current build arriving after a newer build does not clear the pending reload", () => {
  const h = makeHarness({ current: "build-a" })
  h.tracker.note("build-b")
  h.tracker.note("build-a")
  expect(h.tracker.pendingBuild()).toBe("build-b")

  h.tracker.note("build-c")
  expect(h.tracker.pendingBuild()).toBe("build-c")
  expect(h.tracker.apply()).toBe(true)
  expect(h.reloads()).toBe(1)
})

test("unknown current build or broken storage never reloads", () => {
  const empty = makeHarness({ current: "" })
  empty.tracker.note("build-b")
  expect(empty.tracker.apply()).toBe(false)
  expect(empty.reloads()).toBe(0)

  const broken = makeHarness({
    current: "build-a",
    storage: {
      length: 0,
      clear: () => {},
      key: () => null,
      removeItem: () => {},
      getItem: () => {
        throw new Error("blocked")
      },
      setItem: () => {
        throw new Error("blocked")
      },
    },
  })
  broken.tracker.note("build-b")
  expect(broken.tracker.apply()).toBe(false)
  expect(broken.reloads()).toBe(0)
})

test("remembered history stays bounded", () => {
  const storage = memoryStorage()
  const h = makeHarness({ current: "build-0", storage })
  let tracker = h.tracker
  for (let i = 1; i <= 25; i++) {
    tracker.note(`build-${i}`)
    expect(tracker.apply()).toBe(true)
    tracker = h.reboot(`build-${i}`)
  }
  const saved = JSON.parse(storage.getItem(STORAGE_KEY)!) as { older: string[]; tried: string[] }
  expect(saved.older.length).toBeLessThanOrEqual(20)
  expect(saved.tried.length).toBeLessThanOrEqual(20)
  expect(saved.older).toContain("build-24")
  expect(saved.older).not.toContain("build-0")
})

test("held upload or download work marks the page busy", () => {
  const before = globalThis.window
  globalThis.window = new EventTarget() as never
  try {
    expect(isPageBusy(undefined)).toBe(false)
    const release = keepPage()
    expect(isPageBusy(undefined)).toBe(true)
    release()
    expect(isPageBusy(undefined)).toBe(false)
  } finally {
    globalThis.window = before
  }
})
