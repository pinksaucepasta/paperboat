import { describe, expect, test } from "bun:test"
import { loadGhosttyCores } from "./ghostty-core"
import {
  historyCoreOptions,
  loadHistory,
  paintScreen,
  replayChunks,
  type HistoryChunk,
  type HistoryPage,
} from "./history"
import { terminalText } from "./reattach"

const cores = await loadGhosttyCores(new URL("../../public/terminal/ghostty-vt-0.6.1.wasm", import.meta.url).href)
const core = (columns = 40, rows = 6) => {
  const made = cores(historyCoreOptions)
  made.init(columns, rows)
  return made
}
const bytes = (text: string) => new TextEncoder().encode(text)
const screenRows = (from: ReturnType<typeof core>) => terminalText(from).replace(/\n+$/, "")

// The bytes of cli/internal/hostruntime/session TestArchiveGoldenScreenForTheConsole: printing, a size change, a full
// screen program before and another one running now, wide characters.
const before =
  Array.from({ length: 30 }, (_, i) => `line ${i + 1}\r\n`).join("") +
  "\x1b[?1049h\x1b[2J\x1b[Hfull screen program\x1b[?1049l"
const after =
  "wide 漢字 text that wraps over the thirty columns of this window\r\n\x1b[32mgreen\x1b[0m\r\n\x1b[?1049h\x1b[2J\x1b[H\x1b[7meditor\x1b[0m\r\n~\r\n~ last prompt"
// What the machine's screen serializes to there, without scrollback (printed by that Go test).
const goldenScreen =
  "\x1b[8;8;30tline 28\r\nline 29\r\nline 30\r\nwide 漢字 text that wraps over the thirty columns of this window\r\n\x1b[32mgreen\x1b[1B\x1b[5D\x1b[0m\x1b[?1049h\x1b[H\x1b[7meditor\r\n\x1b[0m~\r\n~ last prompt"

const chunk = (start: number, text: string, columns: number, rows: number): HistoryChunk => ({
  start: String(start),
  end: String(start + bytes(text).length),
  columns,
  rows,
  modes: "",
  data: bytes(text),
})

/** A core that saw everything as it happened. */
function sawAll(live: string) {
  const reference = core()
  reference.writeString(before)
  reference.resize(30, 8)
  reference.writeString(after)
  reference.writeString(live)
  return reference
}

describe("history, then the screen, then what came after", () => {
  const live = " more\x1b[?1049l\r\nback at the shell\r\n$ "
  const beforeLength = bytes(before).length

  test("is exactly what a terminal that saw it all shows, scrollback and both screens", async () => {
    const joined = core()
    await replayChunks(joined, [chunk(0, before, 40, 6), chunk(beforeLength, after, 30, 8)], true)
    paintScreen(joined, bytes(goldenScreen))
    const reference = sawAll("")
    expect(screenRows(joined)).toBe(screenRows(reference))
    joined.writeString(live)
    expect(screenRows(joined)).toBe(screenRows(sawAll(live)))
    expect(screenRows(joined)).toContain("line 1\nline 2\n")
    expect(screenRows(joined).match(/back at the shell|wide 漢字/g)).toHaveLength(2)
  })

  test("a first chunk cut mid-sequence starts at its first full line", async () => {
    const cut = "1;3mlost\r\nkept one\r\nkept two\r\n$ "
    const joined = core()
    await replayChunks(joined, [chunk(500, cut, 40, 6)], false)
    expect(screenRows(joined)).toBe("kept one\nkept two\n$")
  })

  test("an unfinished sequence at the boundary does not swallow the screen", async () => {
    const joined = core()
    await replayChunks(joined, [chunk(0, "one\r\n\x1b]0;half a tit", 40, 6)], true)
    paintScreen(joined, bytes("one\r\ntwo"))
    expect(screenRows(joined)).toBe("one\ntwo")
  })

  test("a replay answers nothing, rings nothing and sets no title or clipboard", async () => {
    const joined = core()
    await replayChunks(joined, [chunk(0, "\x07\x1b]0;old title\x07\x1b]52;c;aGk=\x07\x1b[6n\x1b[c done", 40, 6)], true)
    expect([joined.getResponse(), joined.getBellCount(), joined.getClipboardWrite()]).toEqual([null, 0, null])
    expect(joined.getTitle()).toBeNull()
  })

  test("20,000 lines are kept", async () => {
    const lines = Array.from({ length: 20_000 }, (_, i) => `entry ${i + 1} ${"x".repeat(40)}\r\n`).join("")
    const joined = core(100, 30)
    const began = performance.now()
    await replayChunks(joined, [chunk(0, lines, 100, 30)], true)
    const rows = screenRows(joined).split("\n")
    console.log(
      `history: 20000 lines of ${bytes(lines).length} bytes replayed in ${Math.round(performance.now() - began)} ms, ` +
        `${joined.getScrollbackCount()} rows of scrollback`,
    )
    expect(rows[0]).toStartWith("entry 1 ")
    expect(rows.at(-1)).toStartWith("entry 20000 ")
    expect(rows).toHaveLength(20_000)
  })
})

describe("loading", () => {
  const page = (chunks: HistoryChunk[], next: string, boundary = "0", screen = ""): HistoryPage => ({
    boundary,
    screen: bytes(screen),
    chunks,
    next_before: next,
  })

  /** Waits for what a load does, however busy this machine is; the test's own time limit ends it. */
  const until = async (done: () => boolean) => {
    while (!done()) await new Promise((resolve) => setTimeout(resolve, 1))
  }

  test("asks page by page, takes output received meanwhile once, and waits to be allowed to swap", async () => {
    const asked: string[] = []
    let allowed = false
    let refused = 0
    let swapped: ReturnType<typeof core> | undefined
    const load = loadHistory({
      fetch: async (from) => {
        asked.push(from)
        await new Promise((resolve) => setTimeout(resolve, 5))
        return from === "0"
          ? page([chunk(5, "two\r\n", 40, 6)], "5", "10", "one\r\ntwo\r\n")
          : page([chunk(0, "one\r\n", 40, 6)], "0")
      },
      core: () => cores(historyCoreOptions),
      swap: (made) => (allowed ? ((swapped = made), true) : (refused++, false)),
      retryMs: 1,
    })
    // Sent before the boundary and already in the pages; then partly; then new.
    load.output({ channel: 1, start: "3", data: bytes("o\r\n") })
    load.output({ channel: 1, start: "8", data: bytes("\r\nthree") })
    await until(() => refused > 0)
    expect(swapped).toBeUndefined()
    load.output({ channel: 1, start: "15", data: bytes(" four") })
    allowed = true
    await until(() => swapped !== undefined)
    expect(asked).toEqual(["0", "5"])
    expect(screenRows(swapped!)).toBe("one\ntwo\nthree four")
  })

  test("stops asking a machine whose pages do not go back", async () => {
    const asked: string[] = []
    let swaps = 0
    loadHistory({
      fetch: async (from) => {
        asked.push(from)
        if (asked.length > 5) throw new Error("asked for ever")
        return page([chunk(5, from === "0" ? "two\r\n" : "", 40, 6)], "5", "10", "two\r\n")
      },
      core: () => cores(historyCoreOptions),
      swap: () => (swaps++, true),
    })
    await until(() => swaps > 0)
    expect(asked).toEqual(["0", "5"])
    expect(swaps).toBe(1)
  })

  test("a canceled load never swaps", async () => {
    let swaps = 0
    const load = loadHistory({
      fetch: async () => page([chunk(0, "x", 40, 6)], "0", "1", "x"),
      core: () => cores(historyCoreOptions),
      swap: () => (swaps++, true),
    })
    load.cancel()
    await new Promise((resolve) => setTimeout(resolve, 10))
    expect(swaps).toBe(0)
  })
})
