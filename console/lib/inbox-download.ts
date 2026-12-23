import type { InboxFile } from "@/lib/files"
import { ApiError } from "@/lib/api"
import { ChannelClosed, machines, type MachineChannels } from "@/lib/terminal/machine-channel"

/**
 * Downloads an Inbox file from the machine over the page's encrypted channel, in ranges: several in flight, written in
 * order as they arrive, so a large file is never held in memory. A lost connection continues where it stopped as long
 * as the file on the machine is still the same one.
 */

const rangeBytes = 1 << 20
/**
 * How many ranges to have in flight after one brought `bytes` (its own and those before it) in `ms`: about a second of the
 * line, so a long way to the machine never leaves it idle and a lost connection costs a second, not minutes.
 */
export const rangesInFlight = (bytes: number, ms: number) =>
  Math.min(16, Math.max(2, Math.ceil(((bytes / Math.max(ms, 1)) * 1000) / rangeBytes)))
/** Waits between attempts that got nothing; any progress starts them over. */
const retryDelays = [1000, 2000, 5000, 10_000, 15_000]
/** Smaller files go through a Blob; larger ones through the browser's private file storage. */
const storeFrom = 32 << 20
const storeFolder = "inbox-downloads"

/** Where the bytes go until the browser saves them. */
export type Sink = {
  write(data: Uint8Array<ArrayBuffer>): Promise<void>
  /** The whole file, when every byte is written. */
  finish(): Promise<Blob>
  discard(): Promise<void>
}

/** Each part becomes the browser's own (it keeps large blobs on disk), not the page's memory. */
function blobSink(): Sink {
  let parts: Blob[] = []
  return {
    write: async (data) => void parts.push(new Blob([data])),
    finish: async () => new Blob(parts, { type: "application/octet-stream" }),
    discard: async () => void (parts = []),
  }
}

async function fileSink(): Promise<Sink> {
  const folder = await (await navigator.storage.getDirectory()).getDirectoryHandle(storeFolder, { create: true })
  await sweep(folder)
  const name = crypto.randomUUID()
  const handle = await folder.getFileHandle(name, { create: true })
  const writable = await handle.createWritable()
  return {
    write: (data) => writable.write(data),
    finish: async () => {
      await writable.close()
      return handle.getFile()
    },
    discard: async () => {
      await writable.abort().catch(() => undefined)
      await folder.removeEntry(name).catch(() => undefined)
    },
  }
}

/** A closed page leaves its half files behind: whatever a day old is nobody's any more. */
async function sweep(folder: FileSystemDirectoryHandle) {
  for await (const [name, handle] of folder.entries()) {
    if (handle.kind !== "file") continue
    const file = await (handle as FileSystemFileHandle).getFile().catch(() => undefined)
    if (file && Date.now() - file.lastModified > 86_400_000) await folder.removeEntry(name).catch(() => undefined)
  }
}

/** Private file storage is missing in some private windows and older browsers; a Blob works everywhere. */
const openSink = (size: number): Promise<Sink> => (size < storeFrom ? Promise.resolve(blobSink()) : fileSink().catch(blobSink))

export type InboxDownload = {
  /** Reads what is still missing. After a failure it may be called again and continues. */
  run(): Promise<{ blob: Blob; name: string }>
  /** Ends it and drops what was stored. */
  cancel(): void
  discard(): void
}

const canceled = () => new DOMException("Canceled.", "AbortError")

export function inboxDownload(
  source: { machineId: string; workspace: string; file: Pick<InboxFile, "id" | "name" | "size"> },
  onProgress: (receivedBytes: number, totalBytes: number) => void,
  steps: { read: MachineChannels["read"]; sink: (size: number) => Promise<Sink>; wait: (ms: number) => Promise<unknown> } = {
    read: machines.read,
    sink: openSink,
    wait: (ms) => new Promise((resolve) => setTimeout(resolve, ms)),
  },
): InboxDownload {
  let sink: Sink | undefined
  let stopped = false
  let written = 0
  let inFlight = 4
  let size = source.file.size
  let etag: string | undefined
  let name = source.file.name

  const read = async (offset: number) => {
    const [asked, before] = [performance.now(), written]
    const answer = await steps.read(source.machineId, source.workspace, { file_id: source.file.id, offset, length: rangeBytes, etag })
    inFlight = rangesInFlight(offset + answer.data.byteLength - before, performance.now() - asked)
    return answer
  }

  /** Reads from `written` to the end, `inFlight` ranges at a time, writing them in order. */
  const readRest = async (sink: Sink) => {
    const queue: ReturnType<typeof read>[] = []
    let next = written
    try {
      do {
        // The first answer names the content every later range must continue, so it goes alone.
        while (queue.length < (etag === undefined ? 1 : inFlight) && (next < size || etag === undefined)) {
          const range = read(next)
          range.catch(() => undefined) // awaited in order below; a later one may fail first
          queue.push(range)
          next += rangeBytes
        }
        const { range, data } = await queue.shift()!
        if (stopped) throw canceled()
        if (etag === undefined) ({ etag, size, name } = range)
        await sink.write(data)
        written += data.byteLength
        onProgress(written, size)
      } while (written < size)
    } finally {
      await Promise.allSettled(queue)
    }
  }

  const discard = () => {
    void sink?.discard()
    sink = undefined
    written = 0
    etag = undefined
  }

  return {
    async run() {
      if (stopped) throw canceled()
      for (let idle = 0; ; ) {
        const before = written
        try {
          sink ??= await steps.sink(size)
          if (etag === undefined || written < size) await readRest(sink)
          if (stopped) throw canceled()
          return { blob: await sink.finish(), name }
        } catch (error) {
          if (stopped) throw canceled()
          if (error instanceof DOMException && error.name === "QuotaExceededError") {
            discard()
            throw new Error("This browser has no room to store the file. Free some disk space, then try again.")
          }
          if (error instanceof ApiError && error.code === "inbox_file_changed") discard()
          if (written > before) idle = 0
          if (!(error instanceof ChannelClosed) || idle >= retryDelays.length) throw error
          await steps.wait(retryDelays[idle++])
        }
      }
    },
    cancel() {
      stopped = true
      discard()
    },
    discard,
  }
}
