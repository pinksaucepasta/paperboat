import { expect, test } from "bun:test"
import {
  BUILD_HEADER,
  createVersionTracker,
  isPageBusy,
  noteBuildHeader,
  readVersionState,
  RETRY_AFTER_MS,
  STORAGE_KEY,
} from "./app-version"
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
  storageGetter?: () => Pick<Storage, "getItem" | "setItem"> | undefined
  now?: number
}) {
  let current = initial.current
  let busy = initial.busy ?? false
  let online = initial.online ?? true
  let now = initial.now ?? 1_000
  let reloads = 0
  const storage = initial.storage ?? memoryStorage()
  const readStorage = initial.storageGetter ?? (() => storage)
  const make = () =>
    createVersionTracker({
      current: () => current,
      storage: readStorage,
      online: () => online,
      busy: () => busy,
      reload: () => void reloads++,
      now: () => now,
    })
  const tracker = make()
  tracker.init()
  return {
    tracker,
    storage,
    reloads: () => reloads,
    setBusy: (next: boolean) => (busy = next),
    setOnline: (next: boolean) => (online = next),
    advance: (ms: number) => (now += ms),
    reboot(next: string) {
      current = next
      const rebooted = make()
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

test("a/b overlap: if reload lands back on the old build, it waits 10 minutes before trying the same target again", () => {
  const h = makeHarness({ current: "build-a", now: 10_000 })
  h.tracker.note("build-b")
  expect(h.tracker.apply()).toBe(true)
  expect(h.reloads()).toBe(1)

  // The load balancer sent the reload back to slot a: no circle within 10 minutes.
  const same = h.reboot("build-a")
  expect(readVersionState(h.storage)?.older).toEqual([])
  expect(readVersionState(h.storage)?.tried).toEqual({ "build-b": 10_000 })

  h.advance(RETRY_AFTER_MS - 1)
  same.note("build-b")
  expect(same.apply()).toBe(false)
  expect(h.reloads()).toBe(1)

  // A later deploy to build-c still reloads right away.
  same.note("build-c")
  expect(same.apply()).toBe(true)
  expect(h.reloads()).toBe(2)

  // Once 10 minutes have passed, build-b may be retried so the tab does not stay stuck on build-a.
  const stillOld = h.reboot("build-a")
  h.advance(1)
  stillOld.note("build-b")
  expect(stillOld.apply()).toBe(true)
  expect(h.reloads()).toBe(3)
})

test("never reloads back to an older build this tab already ran, even after 10 minutes", () => {
  const h = makeHarness({ current: "build-a" })
  h.tracker.note("build-b")
  expect(h.tracker.apply()).toBe(true)

  // Reload landed on build-b; build-a is now recorded as older.
  const next = h.reboot("build-b")
  expect(readVersionState(h.storage)?.older).toEqual(["build-a"])

  // During a/b drain or later, an API answer comes back from build-a.
  h.advance(RETRY_AFTER_MS * 2)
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

test("unknown current build, broken storage, or a throwing sessionStorage getter never throw or reload", () => {
  const empty = makeHarness({ current: "" })
  empty.tracker.note("build-b")
  expect(empty.tracker.apply()).toBe(false)
  expect(empty.reloads()).toBe(0)

  const broken = makeHarness({
    current: "build-a",
    storage: {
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

  const throwingGetter = makeHarness({
    current: "build-a",
    storageGetter: () => {
      throw new DOMException("SecurityError", "SecurityError")
    },
  })
  expect(() => throwingGetter.tracker.init()).not.toThrow()
  expect(() => throwingGetter.tracker.note("build-b")).not.toThrow()
  expect(throwingGetter.tracker.apply()).toBe(false)
  expect(throwingGetter.reloads()).toBe(0)

  const beforeWindow = globalThis.window
  const restricted = {}
  Object.defineProperty(restricted, "sessionStorage", {
    get() {
      throw new DOMException("SecurityError", "SecurityError")
    },
  })
  globalThis.window = restricted as never
  try {
    const response = new Response(null, { headers: { [BUILD_HEADER]: "build-b" } })
    expect(() => noteBuildHeader(response)).not.toThrow()
  } finally {
    globalThis.window = beforeWindow
  }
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
  const saved = JSON.parse(storage.getItem(STORAGE_KEY)!) as { older: string[]; tried: Record<string, number> }
  expect(saved.older.length).toBeLessThanOrEqual(20)
  expect(Object.keys(saved.tried).length).toBeLessThanOrEqual(20)
  expect(saved.older).toContain("build-24")
  expect(saved.older).not.toContain("build-0")
})

test("held work, dialogs, one-time secrets, recovery codes, and unsaved editors mark the page busy", () => {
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

  const fakeDoc = (matching: string) =>
    ({
      querySelectorAll: (selector: string) =>
        selector.includes(matching)
          ? [{ isConnected: true, checkVisibility: () => true, getClientRects: () => [{}] }]
          : [],
    }) as unknown as Document

  expect(isPageBusy(fakeDoc('[role="dialog"]'))).toBe(true)
  expect(isPageBusy(fakeDoc('[role="alertdialog"]'))).toBe(true)
  expect(isPageBusy(fakeDoc("[data-secret]"))).toBe(true)
  expect(isPageBusy(fakeDoc("[data-recovery-codes]"))).toBe(true)
  expect(isPageBusy(fakeDoc("[data-unsaved]"))).toBe(true)
  expect(isPageBusy(fakeDoc("[data-nothing]"))).toBe(false)
})
