import { expect, test } from "bun:test"
import { ApiError } from "@/lib/api"
import { inboxDownload, pipedInboxFile, rangesInFlight, type Sink } from "@/lib/inbox-download"
import type { BrowserTerminalAPI, MachineRequest } from "@/lib/terminal/browser-terminal-wasm"
import { ChannelClosed, machineChannels } from "@/lib/terminal/machine-channel"

const MiB = 1 << 20
/** Copied from, not computed per byte: making tens of MiB one by one took seconds and ran into the test's time limit. */
const pattern = Uint8Array.from({ length: MiB + 251 }, (_, i) => i % 251)

/** A machine holding one file of `size` bytes whose byte i is i % 251, and the browser's store for it. */
function fixture(size: number, fail: (offset: number) => Error | undefined | void = () => undefined) {
  const state = {
    asks: [] as { offset: number; etag?: string }[],
    inFlight: 0,
    most: 0,
    waits: [] as number[],
    stored: [] as Uint8Array[],
    discarded: 0,
    etag: "v1",
  }
  const sink: Sink = {
    write: async (data) => void state.stored.push(data),
    finish: async () => new Blob(state.stored as Uint8Array<ArrayBuffer>[]),
    discard: async () => void ((state.stored = []), state.discarded++),
  }
  const steps = {
    read: async (_: string, __: string, { offset = 0, length = 0, etag }: Omit<MachineRequest, "action">) => {
      state.asks.push({ offset, etag })
      state.most = Math.max(state.most, ++state.inFlight)
      await new Promise((resolve) => setTimeout(resolve, 0))
      state.inFlight--
      const failure = fail(offset)
      if (failure) throw failure
      if (etag && etag !== state.etag) throw new ApiError(0, "inbox_file_changed", "The file changed on the machine.")
      const data = pattern.slice(offset % 251, (offset % 251) + Math.min(length, size - offset))
      return { range: { name: "report.pdf", size, etag: state.etag, offset, length: data.length }, data }
    },
    sink: async () => sink,
    wait: async (ms: number) => void state.waits.push(ms),
  }
  const progress: number[] = []
  const download = inboxDownload(
    { machineId: "machine_1", workspace: "personal", file: { id: "0123456789abcdef", name: "report.pdf", size } },
    (bytes) => progress.push(bytes),
    steps,
  )
  return { state, progress, download, steps }
}

const intact = async (blob: Blob, size: number) => {
  const bytes = new Uint8Array(await blob.arrayBuffer())
  return bytes.length === size && bytes.every((byte, i) => byte === i % 251)
}

test("a file arrives whole and in order, a few ranges at a time, all of the content the first range named", async () => {
  const size = 9 * MiB + 17
  const { state, progress, download } = fixture(size)
  const { blob, name } = await download.run()
  expect(await intact(blob, size)).toBe(true)
  expect(name).toBe("report.pdf")
  expect(state.asks.map((ask) => ask.offset / MiB)).toEqual([0, 1, 2, 3, 4, 5, 6, 7, 8, 9])
  expect(state.asks.map((ask) => ask.etag)).toEqual([undefined, ...Array(9).fill("v1")])
  expect(state.most).toBeGreaterThan(1)
  expect(progress.at(-1)).toBe(size)
})

test("about a second of the line is in flight, whatever its speed and length", () => {
  expect(rangesInFlight(4 * MiB, 350)).toBe(12)
  expect(rangesInFlight(16 * MiB, 350)).toBe(16)
  expect(rangesInFlight(2 * MiB, 16_000)).toBe(2) // 1 Mbit/s
  expect(rangesInFlight(MiB, 0)).toBe(16)
})

test("a piped file is read as it is sent on: in order, only a few ranges ahead, again from where the receiver stands", async () => {
  const size = 40 * MiB + 5
  const { state, steps } = fixture(size)
  const file = pipedInboxFile(
    { machineId: "m", workspace: "personal", file: { id: "f", name: "report.pdf", size }, etag: "v1", sha256: "s" },
    steps,
  )
  const check = (data: Uint8Array, from: number) =>
    data[0] === from % 251 && data.at(-1) === (from + data.length - 1) % 251
  let at = 0
  for (; at < 3 * MiB; at += MiB) expect(check(await file.read(at), at)).toBe(true)
  await new Promise((resolve) => setTimeout(resolve, 20))
  expect(state.asks.length).toBeLessThanOrEqual(3 + 17) // the receiver stands still: 16 ranges and one handed over, not the file
  // The receiver kept less than it was given.
  for (at = MiB + 100; at < size;) {
    const data = await file.read(at)
    expect(data.length).toBe(Math.min(MiB, size - at))
    expect(check(data, at)).toBe(true)
    at += data.length
  }
  expect(at).toBe(size)
  file.cancel()

  state.etag = "v2"
  await expect(file.read(0)).rejects.toMatchObject({ code: "inbox_file_changed" })
  expect(file.failure()).toBeInstanceOf(ApiError)
})

test("a piped file whose pieces are given away goes on at the right place after a lost connection", async () => {
  const size = 24 * MiB + 5
  const lost = new Set([20])
  const { state, steps } = fixture(size, (offset) =>
    lost.delete(offset / MiB) ? new ChannelClosed("lost") : undefined,
  )
  const file = pipedInboxFile(
    { machineId: "m", workspace: "personal", file: { id: "f", name: "report.pdf", size }, etag: "v1", sha256: "s" },
    steps,
  )
  for (let at = 0; at < size;) {
    const data = await file.read(at).then((data) => structuredClone(data, { transfer: [data.buffer] }))
    expect([data[0], data.at(-1)]).toEqual([at % 251, (at + data.length - 1) % 251])
    at += data.length
  }
  await new Promise((resolve) => setTimeout(resolve, 5))
  expect(lost.size).toBe(0)
  expect(file.failure()).toBeUndefined()
  expect(state.waits).toEqual([1000])
})

test("an empty file is a file", async () => {
  const { state, download } = fixture(0)
  expect((await download.run()).blob.size).toBe(0)
  expect(state.asks).toHaveLength(1)
})

test("a lost connection continues from what was stored, and progress starts the waits over", async () => {
  const lost = new Set([3, 25]) // further apart than what is in flight
  const { state, download } = fixture(28 * MiB, (offset) =>
    lost.delete(offset / MiB) ? new ChannelClosed("lost") : undefined,
  )
  expect(await intact((await download.run()).blob, 28 * MiB)).toBe(true)
  expect(state.waits).toEqual([1000, 1000])
  expect(state.asks.filter((ask) => ask.offset === 0)).toHaveLength(1)
  expect(state.discarded).toBe(0)
})

test("a machine that stays away fails after bounded waits, and trying again continues", async () => {
  let away = true
  const { state, download } = fixture(4 * MiB, (offset) =>
    away && offset >= 2 * MiB ? new ChannelClosed("The connection to the machine was lost.") : undefined,
  )
  await expect(download.run()).rejects.toThrow("The connection to the machine was lost.")
  expect(state.waits).toEqual([1000, 2000, 5000, 10_000, 15_000])
  away = false
  expect(await intact((await download.run()).blob, 4 * MiB)).toBe(true)
  expect(state.asks.filter((ask) => ask.offset === 0)).toHaveLength(1)
})

test("a file that changed on the machine is never stitched together", async () => {
  const { state, download } = fixture(4 * MiB, (offset) => {
    if (offset === 2 * MiB) state.etag = "v2"
    return undefined
  })
  await expect(download.run()).rejects.toThrow("The file changed on the machine.")
  expect(state.discarded).toBe(1)
  expect(await intact((await download.run()).blob, 4 * MiB)).toBe(true)
  expect(state.stored).toHaveLength(4)
})

test("canceling stops it and drops what was stored", async () => {
  const { state, download } = fixture(50 * MiB, (offset) => void (offset === 5 * MiB && download.cancel()))
  await expect(download.run()).rejects.toMatchObject({ name: "AbortError" })
  expect(state.discarded).toBe(1)
  expect(state.asks.length).toBeLessThan(25)
})

/** Channels over a fake worker: which connections were opened and left. */
function channels(options: { closeAfter?: number } = {}) {
  const log = { opened: [] as string[], left: [] as string[], closers: new Map<string, () => void>(), asked: 0 }
  const browser = {
    leave: (id: string) => log.left.push(id),
    machineRequest: async (id: string) => {
      if (++log.asked === options.closeAfter) return { error: "connection_closed", message: "gone" }
      await new Promise((resolve) => setTimeout(resolve, 1))
      return { result: id }
    },
  } as unknown as BrowserTerminalAPI
  const api = machineChannels({
    load: async () => browser,
    connect: async (_, machineId, __, closed) => {
      const id = `${machineId}#${log.opened.filter((entry) => entry === machineId).length + 1}`
      log.opened.push(machineId)
      log.closers.set(id, closed)
      return id
    },
  })
  return { log, ask: (machineId: string) => api.request<string>(machineId, "personal", { action: "inbox-list" }) }
}

test("requests to one machine share one connection; one that ended is replaced", async () => {
  const { log, ask } = channels()
  expect(await Promise.all([ask("m1"), ask("m1"), ask("m1")])).toEqual(["m1#1", "m1#1", "m1#1"])
  log.closers.get("m1#1")!()
  expect(await ask("m1")).toBe("m1#2")
  expect(log.opened).toEqual(["m1", "m1"])
})

test("a request whose connection is gone is asked again on a new one", async () => {
  const { log, ask } = channels({ closeAfter: 1 })
  expect(await ask("m1")).toBe("m1#2")
  expect(log.left).toEqual(["m1#1"])
})

test("many machines are asked over a bounded number of connections", async () => {
  const { log, ask } = channels()
  const names = Array.from({ length: 40 }, (_, i) => `m${i}`)
  expect(await Promise.all(names.map(ask))).toEqual(names.map((name) => `${name}#1`))
  await new Promise((resolve) => setTimeout(resolve, 5))
  expect(log.opened).toHaveLength(40)
  expect(log.left.length).toBeGreaterThanOrEqual(34) // at most six are kept
})

test("a folder is read to the size its first range names, and a file inside it by its path", async () => {
  const size = 2 * MiB + 5
  const { steps } = fixture(size)
  const asked: Omit<MachineRequest, "action">[] = []
  const read: typeof steps.read = (machine, workspace, ask) => (asked.push(ask), steps.read(machine, workspace, ask))
  const folder = { id: "0123456789abcdef", name: "photos", size: 0, folder: true }
  const source = { machineId: "machine_1", workspace: "personal", file: folder }
  const totals: number[] = []
  const whole = await inboxDownload(source, (_, total) => totals.push(total), { ...steps, read }).run()
  expect(await intact(whole.blob, size)).toBe(true)
  expect(new Set(totals)).toEqual(new Set([size]))
  expect(asked.every((ask) => !("path" in ask))).toBe(true)
  asked.length = 0
  await inboxDownload({ ...source, file: { ...folder, size }, path: "2026/a b.jpg" }, () => undefined, {
    ...steps,
    read,
  }).run()
  expect(asked.length > 0 && asked.every((ask) => ask.path === "2026/a b.jpg")).toBe(true)
})
