import { expect, test } from "bun:test"

// The worker is shared by every terminal on the page, so a view unmounting while it loads must not end it.
test("consumers share one runtime and none of them can terminate it", async () => {
  let terminated = 0
  class FakeWorker {
    onmessage: ((event: { data: unknown }) => void) | null = null
    onerror: unknown = null
    onmessageerror: unknown = null
    postMessage(message: { type: string; id: number }) {
      if (message.type === "call")
        queueMicrotask(() => this.onmessage?.({ data: { type: "result", id: message.id, value: null } }))
    }
    terminate() {
      terminated++
    }
  }
  const saved = { Worker: globalThis.Worker, window: (globalThis as { window?: unknown }).window }
  Object.assign(globalThis, { Worker: FakeWorker, window: globalThis })
  try {
    const { loadBrowserTerminal } = await import("./browser-terminal-wasm")
    const [unmounted, live] = await Promise.all([loadBrowserTerminal(), loadBrowserTerminal()])
    expect(unmounted).toBe(live)
    expect("dispose" in unmounted).toBe(false)
    unmounted.leave("connection_gone")
    await live.activity("connection_live")
    expect(terminated).toBe(0)
  } finally {
    Object.assign(globalThis, saved)
  }
})

// A stopped worker must not leave the terminal in transport-error for good. The rejection is
// typed so the terminal reconnects, and the next load starts a fresh worker.
test("a stopped worker rejects with WorkerStopped and the next load starts a fresh one", async () => {
  const workers: { onerror: (() => void) | null }[] = []
  class FakeWorker {
    onmessage: ((event: { data: unknown }) => void) | null = null
    onerror: (() => void) | null = null
    onmessageerror: unknown = null
    constructor() {
      workers.push(this)
    }
    postMessage(message: { type: string; id: number; method: string }) {
      if (message.type !== "call" || message.method === "activity") return
      queueMicrotask(() => this.onmessage?.({ data: { type: "result", id: message.id, value: null } }))
    }
    terminate() {}
  }
  const saved = { Worker: globalThis.Worker, window: (globalThis as { window?: unknown }).window }
  Object.assign(globalThis, { Worker: FakeWorker, window: globalThis })
  try {
    // A fresh module instance: the first test left its runtime in the module-level singleton.
    const { loadBrowserTerminal, WorkerStopped } = (await import(
      "./browser-terminal-wasm?stopped" as string
    )) as typeof import("./browser-terminal-wasm")
    const first = await loadBrowserTerminal()
    const before = workers.length
    const waiting = first.activity("connection_live")
    workers.at(-1)!.onerror!()
    await expect(waiting).rejects.toBeInstanceOf(WorkerStopped)
    await expect(waiting).rejects.toMatchObject({ trigger: "worker-error" })
    // The ready call was the last one the worker answered before it stopped.
    await expect(waiting).rejects.toHaveProperty(
      "record",
      expect.stringMatching(/^worker-error at \S+Z; last answered ready at \S+Z$/),
    )
    const second = await loadBrowserTerminal()
    expect(second).not.toBe(first)
    expect(workers.length).toBe(before + 1)
  } finally {
    Object.assign(globalThis, saved)
  }
})

// The worker refuses a method it does not list, and the page may ignore the refusal: nobody saw that "visible" never left.
test("the worker takes every method the page calls", async () => {
  const page = await Bun.file(new URL("./browser-terminal-wasm.ts", import.meta.url)).text()
  const worker = await Bun.file(new URL("../../public/terminal/browser-terminal-worker.js", import.meta.url)).text()
  const called = new Set([...page.matchAll(/\bcall\(\s*"(\w+)"/g)].map((match) => match[1]))
  const listed = /\[([^\]]*)\]\.includes\(data\.method\)/.exec(worker)?.[1] ?? ""
  const taken = [...listed.matchAll(/"(\w+)"/g), ...worker.matchAll(/data\.method === "(\w+)"/g)].map(
    (match) => match[1],
  )
  expect(called.size).toBeGreaterThan(15)
  expect([...called].filter((method) => !taken.includes(method))).toEqual([])
})
