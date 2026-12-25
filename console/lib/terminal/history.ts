import type { GhosttyCore } from "@wterm/ghostty"

/**
 * The output from before a terminal was attached. A window attaches to a screen and 200 lines above it; the machine
 * keeps the raw output further back and hands it to its owner in pages (cli/internal/hostruntime/session,
 * terminal_archive.go). It is replayed into a second emulator beside the live one, which then takes the live one's
 * place: the pages end at a boundary, the visible screen at that boundary is painted over the replayed one, and the
 * output received from there on follows.
 */

/** How far back a window reads: whichever is reached first. */
export const historyRawBytes = 32 << 20
export const historyLines = 50_000
export const historyCoreOptions = { scrollbackLimit: 64 << 20, scrollbackLines: historyLines }

export type HistoryChunk = {
  start: string
  end: string
  columns: number
  rows: number
  modes: string
  data: Uint8Array
}
/** Chunks are oldest first. The first page also has the boundary and the visible screen there. */
export type HistoryPage = { boundary: string; screen: Uint8Array; chunks: HistoryChunk[]; next_before: string }
/** Live output as the machine sends it: channel 2 is a size change. */
export type HistoryOutput = { channel: number; start: string; data: Uint8Array }

/** Output held for the second emulator before the first page says where it starts. */
const heldBytes = 8 << 20
/** A feed is cut into pieces this large and the page gets a turn after `sliceMs`, so typing never waits on it. */
const sliceBytes = 8 << 10
const sliceMs = 12

const sizeChange = /^\x1b\[8;([1-9]\d{0,2});([1-9]\d{0,2})t/

/** Takes back what a replay may have left on: an unfinished sequence, the other screen, modes and attributes. */
const neutral =
  "\x18\x1b[?1049l\x1b[?47l\x1b[r\x1b[?6l\x1b[?7h\x1b[4l\x1b[0m\x1b(B\x0f\x1b>\x1b[?1l\x1b[?25h" +
  "\x1b[?1000l\x1b[?1002l\x1b[?1003l\x1b[?1004l\x1b[?1006l\x1b[?1015l\x1b[?2004l"

/** A replay answers no question the program once asked, rings nothing and sets no title and no clipboard: what the
 *  emulator collected for the page is taken and thrown away. */
function silence(core: GhosttyCore) {
  while (core.getResponse() !== null);
  core.getBellCount()
  core.getTitle()
  core.getClipboardWrite()
  core.getWorkingDirectory()
}

function write(core: GhosttyCore, data: Uint8Array | string) {
  if (typeof data === "string") core.writeString(data)
  else core.writeRaw(data)
  silence(core)
}

/** Paints the visible screen over the replayed one, leaving the scrollback alone: no line twice, none missing. */
export function paintScreen(core: GhosttyCore, screen: Uint8Array) {
  const head = sizeChange.exec(new TextDecoder().decode(screen.subarray(0, 16)))
  if (head) core.resize(Number(head[2]), Number(head[1]))
  let erase = neutral
  // Row by row: erasing the whole screen at once may push it into the scrollback.
  for (let row = 1; row <= core.getRows(); row++) erase += `\x1b[${row};1H\x1b[2K`
  write(core, `${erase}\x1b[H`)
  write(core, screen.subarray(head ? head[0].length : 0))
}

export function applyOutput(core: GhosttyCore, { channel, data }: Omit<HistoryOutput, "start">) {
  if (channel !== 2) return write(core, data)
  const size = sizeChange.exec(new TextDecoder().decode(data))
  if (size) core.resize(Number(size[2]), Number(size[1]))
}

/** Yields to the page once a turn has run long enough. */
export function slicer(now = () => performance.now()) {
  let since = now()
  return async () => {
    if (now() - since < sliceMs) return
    await new Promise((resolve) => setTimeout(resolve, 0))
    since = now()
  }
}

/** Replays `chunks` (oldest first) into a fresh core. `whole`: they reach back to the terminal's first byte. */
export async function replayChunks(core: GhosttyCore, chunks: HistoryChunk[], whole: boolean, turn = slicer()) {
  const [first] = chunks
  if (!first) return
  core.init(first.columns, first.rows)
  if (!whole) write(core, first.modes)
  for (const [index, chunk] of chunks.entries()) {
    if (core.getCols() !== chunk.columns || core.getRows() !== chunk.rows) core.resize(chunk.columns, chunk.rows)
    // What is cut off at the front begins in the middle of a line, or of a sequence.
    let from = index === 0 && !whole ? chunk.data.indexOf(10) + 1 : 0
    for (; from < chunk.data.length; from += sliceBytes) {
      write(core, chunk.data.subarray(from, from + sliceBytes))
      await turn()
    }
  }
}

const lineCount = (data: Uint8Array) => {
  let count = 0
  for (let at = data.indexOf(10); at >= 0; at = data.indexOf(10, at + 1)) count++
  return count
}

/** The pages from the newest back, one request at a time, up to the window's limits. */
async function collect(fetch: (before: string) => Promise<HistoryPage | null>, stopped: () => boolean) {
  const first = await fetch("0")
  if (!first || stopped()) return null
  const chunks = [...first.chunks]
  let next = first.next_before
  let bytes = 0
  let lines = 0
  const count = (page: HistoryChunk[]) =>
    page.forEach((chunk) => ((bytes += chunk.data.length), (lines += lineCount(chunk.data))))
  count(first.chunks)
  while (next !== "0" && bytes < historyRawBytes && lines < historyLines) {
    const page = await fetch(next)
    if (stopped()) return null
    // A clear or an eviction between pages: what is older no longer joins on.
    if (!page || !page.chunks.length || page.chunks.at(-1)!.end !== next) break
    chunks.unshift(...page.chunks)
    count(page.chunks)
    // A machine that does not go back would be asked for ever.
    if (BigInt(page.next_before) >= BigInt(next)) break
    next = page.next_before
  }
  return { ...first, chunks, whole: chunks.length > 0 && chunks[0].start === "0" }
}

export type HistoryLoad = {
  /** Every output event of the connection from the moment the load started. */
  output(output: HistoryOutput): void
  cancel(): void
}

/**
 * Loads the history and hands over a core that has everything. `swap` puts it in the live one's place and answers
 * false while it must not (the person is scrolled up, selecting or composing); it is asked again until it agrees.
 */
export function loadHistory(steps: {
  fetch: (before: string) => Promise<HistoryPage | null>
  core: () => GhosttyCore
  swap: (core: GhosttyCore) => boolean
  failed?: (reason?: unknown) => void
  retryMs?: number
}): HistoryLoad {
  let stopped = false
  let held: HistoryOutput[] = []
  let size = 0
  let core: GhosttyCore | null = null
  /** Set once the second emulator is up to date: it then takes output as the live one does. */
  let follow: ((output: HistoryOutput) => void) | null = null
  const cancel = () => {
    stopped = true
    held = []
    if (core) core.dispose()
    core = null
  }
  const run = async () => {
    const history = await collect(steps.fetch, () => stopped)
    if (!history || !history.chunks.length) {
      cancel()
      return steps.failed?.() // asked again after the next reattach
    }
    const boundary = BigInt(history.boundary)
    core = steps.core()
    const turn = slicer()
    await replayChunks(core, history.chunks, history.whole, turn)
    if (stopped) return
    paintScreen(core, history.screen)
    // Output may still be on its way from before the boundary: the pages have it already.
    const past = ({ channel, start, data }: HistoryOutput) => {
      const skip = boundary - BigInt(start)
      if (skip < BigInt(data.length))
        applyOutput(core!, { channel, data: skip > 0 ? data.subarray(Number(skip)) : data })
    }
    for (let index = 0; index < held.length && !stopped; index++) {
      past(held[index])
      await turn()
    }
    held = []
    follow = past
    while (!stopped && !steps.swap(core!)) await new Promise((resolve) => setTimeout(resolve, steps.retryMs ?? 250))
    if (stopped) return
    core = null // the terminal owns it now
    stopped = true
  }
  void run().catch((reason) => {
    cancel()
    steps.failed?.(reason)
  })
  return {
    output(output) {
      if (stopped) return
      if (follow) return follow(output)
      size += output.data.length
      if (size > heldBytes) return cancel() // a flood: the screen is what matters then
      held.push({ ...output, data: output.data.slice() })
    },
    cancel,
  }
}
