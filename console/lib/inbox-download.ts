import type { InboxFile } from "@/lib/files"
import { ApiError, idempotencyKey } from "@/lib/api"
import type { PipedFile } from "@/lib/terminal/browser-terminal-wasm"
import { ChannelClosed, machines, type MachineChannels } from "@/lib/terminal/machine-channel"

/**
 * Downloads an Inbox file, a file inside a folder there or a whole folder (as a tar) from the machine over the page's encrypted channel, in ranges: several in flight, written in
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
  const name = idempotencyKey()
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
const openSink = (size: number): Promise<Sink> =>
  size < storeFrom ? Promise.resolve(blobSink()) : fileSink().catch(blobSink)

export type InboxDownload = {
  /** Reads what is still missing. After a failure it may be called again and continues. */
  run(): Promise<{ blob: Blob; name: string }>
  /** Ends it and drops what was stored. */
  cancel(): void
  discard(): void
}

const canceled = () => new DOMException("Canceled.", "AbortError")

export function inboxDownload(
  /** `from` and `etag`: only the rest of that content, from there. */
  source: {
    machineId: string
    workspace: string
    /** Of a folder, `path` names a file inside it; without it the whole folder is read, whose size its first range tells. */
    file: Pick<InboxFile, "id" | "name" | "size" | "folder">
    path?: string
    from?: number
    etag?: string
  },
  onProgress: (receivedBytes: number, totalBytes: number) => void,
  steps: {
    read: MachineChannels["read"]
    sink: (size: number) => Promise<Sink>
    wait: (ms: number) => Promise<unknown>
  } = {
    read: machines.read,
    sink: openSink,
    wait: (ms) => new Promise((resolve) => setTimeout(resolve, ms)),
  },
): InboxDownload {
  let sink: Sink | undefined
  let stopped = false
  let written = source.from ?? 0
  let inFlight = 4
  let size = source.file.folder && !source.path ? Infinity : source.file.size
  let etag = source.etag
  let name = source.file.name

  const read = async (offset: number) => {
    const [asked, before] = [performance.now(), written]
    const answer = await steps.read(source.machineId, source.workspace, {
      file_id: source.file.id,
      ...(source.path && { path: source.path }),
      offset,
      length: rangeBytes,
      etag,
    })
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
        const bytes = data.byteLength // the sink may give the buffer away, which empties it here
        await sink.write(data)
        if (stopped) throw canceled()
        written += bytes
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
      for (let idle = 0; ;) {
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

/**
 * An Inbox file for `uploadToInbox` to send on while it arrives: the download above, handed over range by range, so the
 * page holds only the ranges in flight. The machine named its content (`etag`, `sha256`), which the receiver checks.
 */
export function pipedInboxFile(
  source: {
    machineId: string
    workspace: string
    file: Pick<InboxFile, "id" | "name" | "size">
    etag: string
    sha256: string
  },
  steps?: { read: MachineChannels["read"]; wait: (ms: number) => Promise<unknown> },
): PipedFile & {
  /** Why the machine's side ended, if it did. */ failure: () => Error | undefined
  cancel: () => void
} {
  let download: InboxDownload | undefined
  let next = -1
  let failure: Error | undefined
  let reader: { resolve: (data: Uint8Array<ArrayBuffer>) => void; reject: (error: Error) => void } | undefined
  let held: { data: Uint8Array<ArrayBuffer>; taken: () => void } | undefined

  const handOver = () => {
    if (!reader || !held) return
    next += held.data.byteLength
    reader.resolve(held.data)
    held.taken()
    reader = held = undefined
  }
  const stop = () => {
    download?.cancel()
    held?.taken()
    reader?.reject(canceled())
    download = reader = held = undefined
  }
  const start = (from: number) => {
    stop()
    next = from
    failure = undefined
    const sink: Sink = {
      write: (data) =>
        new Promise((taken) => {
          held = { data, taken }
          handOver()
        }),
      finish: async () => new Blob(),
      discard: async () => undefined,
    }
    const current = (download = inboxDownload({ ...source, from }, () => undefined, {
      read: steps?.read ?? machines.read,
      wait: steps?.wait ?? ((ms) => new Promise((resolve) => setTimeout(resolve, ms))),
      sink: async () => sink,
    }))
    current.run().catch((error: Error) => {
      if (download !== current) return
      failure = error
      reader?.reject(error)
      reader = undefined
    })
  }
  return {
    name: source.file.name,
    size: source.file.size,
    sha256: source.sha256,
    read(from) {
      if (from !== next || failure || !download) start(from)
      return new Promise((resolve, reject) => {
        reader = { resolve, reject }
        handOver()
      })
    },
    failure: () => failure,
    cancel: stop,
  }
}
