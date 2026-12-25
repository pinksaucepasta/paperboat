import { describe, expect, test } from "bun:test"
import { TerminalOutputFlow } from "../../public/terminal/output-flow.js"

type Event = {
  type: string
  connection_id: string
  channel?: number
  stream_id?: number
  start_sequence?: string
  next_sequence?: string
  data?: Uint8Array
  screen?: Uint8Array
}

// The page returns a batch's credit after it has handled it; here that is the next tick.
function flowWithConsumer() {
  const sent: { id: number; events: Event[] }[] = []
  let overflowed = 0
  const queue: (() => void)[] = []
  const flow = new TerminalOutputFlow({
    send: (batch: { id: number; events: Event[] }) => {
      sent.push(batch)
      queue.push(() => flow.consumed(batch.id))
    },
    overflow: () => overflowed++,
    schedule: (callback: () => void) => {
      queue.push(callback)
      return 0 as unknown as ReturnType<typeof setTimeout>
    },
    cancel: () => undefined,
  })
  const drain = () => {
    while (queue.length) queue.shift()!()
  }
  return { flow, sent, drain, overflowed: () => overflowed }
}

const output = (n: number): Event => ({
  type: "output",
  connection_id: "c",
  channel: 1,
  stream_id: 1,
  start_sequence: String(n * 10),
  next_sequence: String(n * 10 + 10),
  data: new Uint8Array(10),
})

describe("worker output flow", () => {
  test("a flood burst of small records is delivered whole, in order, without an overflow", () => {
    const { flow, sent, drain, overflowed } = flowWithConsumer()
    // 2 000 records arrive in one go (the WASM emitted 335 in a single second), before the page consumes any.
    for (let n = 0; n < 2000; n++) expect(flow.push({ ...output(n), channel: n % 2 === 0 ? 1 : 3 })).toBe(true)
    drain()
    expect(overflowed()).toBe(0)
    const got = sent.flatMap((batch) => batch.events).length
    expect(got).toBe(2000)
  })

  test("a burst is posted as it arrives, without waiting for a timer tick", () => {
    // The worker's zero-delay timer never runs during a flood burst; the queue must not grow to the byte limit.
    const sent: { events: Event[] }[] = []
    let overflowed = 0
    const flow = new TerminalOutputFlow({
      send: (batch: { id: number; events: Event[] }) => {
        sent.push(batch)
        flow.consumed(batch.id)
      },
      overflow: () => overflowed++,
      schedule: () => 0 as unknown as ReturnType<typeof setTimeout>,
      cancel: () => undefined,
    })
    for (let n = 0; n < 5000; n++) {
      // 40 KiB records on alternating channels cannot merge: ~200 MB in all, far above the 512 KiB limit.
      flow.push({ ...output(n), channel: n % 2 === 0 ? 1 : 3, data: new Uint8Array(40 << 10) })
    }
    expect(overflowed).toBe(0)
    expect(sent.flatMap((batch) => batch.events).length).toBeGreaterThanOrEqual(4999)
  })

  test("a screen restore replaces what the page has not been sent, and a second one does not overflow", () => {
    const { flow, sent, drain, overflowed } = flowWithConsumer()
    for (let n = 0; n < 5; n++) flow.push(output(n))
    expect(flow.push({ type: "attached", connection_id: "c", screen: new Uint8Array(100) })).toBe(true)
    expect(flow.push({ type: "attached", connection_id: "c", screen: new Uint8Array(100) })).toBe(true)
    drain()
    expect(overflowed()).toBe(0)
    const types = sent.flatMap((batch) => batch.events).map((event) => event.type)
    expect(types.filter((type) => type === "attached").length).toBeGreaterThanOrEqual(1)
    expect(types.at(-1)).toBe("attached")
  })

  test("a resumed reattach's 64 KiB replay on a small terminal is delivered, not dropped for a resync", () => {
    let resyncs = 0
    const sent: { events: Event[] }[] = []
    const flow = new TerminalOutputFlow({
      send: (batch: { events: Event[] }) => sent.push(batch), // not consumed yet: the replay arrives in one burst
      overflow: () => undefined,
      resync: () => resyncs++,
      schedule: () => 0 as unknown as ReturnType<typeof setTimeout>,
      cancel: () => undefined,
    })
    const attached = {
      type: "attached",
      connection_id: "c",
      screen: new Uint8Array(),
      columns: 80,
      rows: 24,
      resumed: true,
    }
    expect(flow.push(attached as Event)).toBe(true)
    const chunk = 4 << 10
    for (let n = 0; n < 16; n++) {
      const replay = {
        ...output(0),
        start_sequence: String(n * chunk),
        next_sequence: String((n + 1) * chunk),
        data: new Uint8Array(chunk),
      }
      expect(flow.push(replay)).toBe(true)
    }
    flow.flush()
    expect(resyncs).toBe(0)
  })

  test("a consumer that cannot keep up lags: output is dropped until the next screen, which is delivered", () => {
    const sent: { events: Event[] }[] = []
    let overflowed = 0
    let resyncs = 0
    const flow = new TerminalOutputFlow({
      send: (batch: { events: Event[] }) => sent.push(batch), // never consumed: the credit window fills
      overflow: () => overflowed++,
      resync: () => resyncs++,
      schedule: () => 0 as unknown as ReturnType<typeof setTimeout>,
      cancel: () => undefined,
      setTimer: (() => 1) as unknown as typeof setTimeout,
      clearTimer: () => undefined,
    })
    for (let n = 0; n < 5000; n++)
      expect(flow.push({ ...output(n), channel: n % 2 === 0 ? 1 : 3, data: new Uint8Array(40 << 10) })).toBe(true)
    expect(overflowed).toBe(0)
    expect(flow.lagging).toBe(true)
    expect(resyncs).toBe(1) // asked for a screen once, however much more output was dropped
    const before = sent.flatMap((batch) => batch.events).length
    expect(flow.push(output(9999))).toBe(true) // dropped while lagging
    expect(flow.push({ type: "attached", connection_id: "c", screen: new Uint8Array(100) })).toBe(true)
    expect(flow.lagging).toBe(false)
    expect(flow.pending.at(-1).event.type).toBe("attached")
    expect(sent.flatMap((batch) => batch.events).length).toBe(before)
  })

  test("a lag works on the browser's own timers, which refuse to be called as a method of another object", () => {
    const real = { setTimeout: globalThis.setTimeout, clearTimeout: globalThis.clearTimeout }
    const strict = (timer: (...args: never[]) => unknown) =>
      function (this: unknown, ...args: never[]) {
        if (this !== undefined && this !== globalThis) throw new TypeError("Illegal invocation")
        return timer(...args)
      }
    Object.assign(globalThis, { setTimeout: strict(real.setTimeout), clearTimeout: strict(real.clearTimeout) })
    try {
      let resyncs = 0
      const flow = new TerminalOutputFlow({ send: () => undefined, overflow: () => undefined, resync: () => resyncs++ })
      for (let n = 0; n < 100; n++) flow.push({ ...output(n), data: new Uint8Array(40 << 10) })
      expect(resyncs).toBe(1)
      flow.push({ type: "attached", connection_id: "c", screen: new Uint8Array(100) })
      expect(flow.lagging).toBe(false)
      flow.close()
    } finally {
      Object.assign(globalThis, real)
    }
  })

  test("the output bound is 8 screens, between one batch and the memory cap", () => {
    const limitAfter = (columns: number, rows: number) => {
      const flow = new TerminalOutputFlow({ send: () => undefined, overflow: () => undefined })
      flow.push({ type: "attached", connection_id: "c", screen: new Uint8Array(10), columns, rows } as Event)
      return flow.limit
    }
    expect(limitAfter(80, 24)).toBe(64 << 10)
    expect(limitAfter(200, 60)).toBe(8 * 200 * 60)
    expect(limitAfter(500, 200)).toBe(512 << 10)
  })

  test("a lag that no screen ever ends overflows once, so the connection is replaced", () => {
    let overflowed = 0
    let timer: (() => void) | null = null
    const flow = new TerminalOutputFlow({
      send: () => undefined,
      overflow: () => overflowed++,
      schedule: () => 0 as unknown as ReturnType<typeof setTimeout>,
      cancel: () => undefined,
      setTimer: ((callback: () => void) => {
        timer = callback
        return 1
      }) as unknown as typeof setTimeout,
      clearTimer: () => undefined,
    })
    for (let n = 0; n < 5000 && !timer; n++)
      flow.push({ ...output(n), channel: n % 2 === 0 ? 1 : 3, data: new Uint8Array(40 << 10) })
    expect(overflowed).toBe(0)
    timer!()
    expect(overflowed).toBe(1)
    expect(flow.closed).toBe(true)
  })
})
