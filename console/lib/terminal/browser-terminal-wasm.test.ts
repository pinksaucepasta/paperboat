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
      if (message.type === "call") queueMicrotask(() => this.onmessage?.({ data: { type: "result", id: message.id, value: null } }))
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
