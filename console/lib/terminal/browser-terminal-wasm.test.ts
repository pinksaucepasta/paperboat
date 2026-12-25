import { expect, test } from "bun:test"

// G-10/G-23/G-31: a terminal view that unmounted while the runtime loaded terminated the one worker
// every other terminal on the page shared, and their calls failed with "The terminal worker stopped".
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

// G-10 webkit after reload: a stopped worker left the terminal in transport-error for good. The rejection is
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
