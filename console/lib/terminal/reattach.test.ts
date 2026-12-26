import { describe, expect, test } from "bun:test"
import { loadGhosttyCores } from "./ghostty-core"
import {
  applyAttachedScreen,
  attachOutcome,
  drawsOwnSize,
  onlyWindow,
  screenSize,
  sizedElsewhere,
  terminalText,
} from "./reattach"

describe("reattach", () => {
  test("a resumed reattach keeps the screen and counts as a replay; a gap fallback resets and counts a gap", () => {
    expect(attachOutcome({ resumed: true })).toEqual({ keepScreen: true, replay: true, gap: false })
    expect(attachOutcome({ gap: true })).toEqual({ keepScreen: false, replay: false, gap: true })
    expect(attachOutcome({})).toEqual({ keepScreen: false, replay: false, gap: false })
  })

  test("a resumed reattach keeps the screen; a fresh or gap attach resets to the host's screen at its boundary", () => {
    const resets: [string, string][] = []
    const reset = (screen: Uint8Array, sequence: string) => resets.push([new TextDecoder().decode(screen), sequence])
    const terminal = { cols: 80, rows: 24, resize: () => expect.unreachable() }
    const size = { columns: 80, rows: 24 }
    expect(applyAttachedScreen({ resumed: true, screen_sequence: "90" }, size, "40", terminal, reset)).toBe("90")
    expect(applyAttachedScreen({ resumed: true, screen_sequence: "90" }, size, "90", terminal, reset)).toBeNull()
    expect(resets).toEqual([])
    const gap = { gap: true, screen: new TextEncoder().encode("$ \r\n[gap]"), screen_sequence: "120" }
    expect(applyAttachedScreen(gap as never, size, "40", terminal, reset)).toBeNull()
    applyAttachedScreen({ screen: new TextEncoder().encode("$ "), screen_sequence: "7" }, size, null, terminal, reset)
    expect(resets).toEqual([
      ["$ \r\n[gap]", "120"],
      ["$ ", "7"],
    ])
  })

  test("a resumed reattach after a resize in the outage replays at the host's size, then the page may fit", async () => {
    const cores = await loadGhosttyCores(new URL("../../public/terminal/ghostty-vt-0.6.1.wasm", import.meta.url).href)
    const core = cores({ scrollbackLimit: 100 })
    core.init(10, 4)
    core.writeString("$ ")
    const terminal = {
      get cols() {
        return core.getCols()
      },
      get rows() {
        return core.getRows()
      },
      resize: (c: number, r: number) => core.resize(c, r),
    }
    terminal.resize(20, 6) // the page fit itself while its connection was dead; the host stayed at 10x4
    const pending = applyAttachedScreen(
      { resumed: true, screen_sequence: "17" },
      { columns: 10, rows: 4 }, // the host's size at the page's sequence
      "2",
      terminal,
      () => expect.unreachable(),
    )
    expect([pending, core.getCols(), core.getRows()]).toEqual(["17", 10, 4])
    core.writeString("x".repeat(15)) // the replay, as the host wrote it at 10 columns
    expect(core.getRowMetadata(0)?.wrapsToNext).toBe(true)
    expect(
      [0, 1].map((row) =>
        Array.from({ length: 10 }, (_, col) => String.fromCodePoint(core.getCell(row, col).char || 32)).join(""),
      ),
    ).toEqual(["$ xxxxxxxx", "xxxxxxx   "])
    core.dispose()
  })

  test("the page draws its own size only while the host has the size this window offered", () => {
    const own = { columns: 120, rows: 40 }
    expect(drawsOwnSize({ ...own }, own)).toBe(true)
    expect(drawsOwnSize({ columns: 45, rows: 30 }, own)).toBe(false) // a phone has it
    expect(drawsOwnSize(own, null)).toBe(false) // nothing offered yet
    expect(drawsOwnSize(null, null)).toBe(false)
  })

  test("another window has the size when the host's is not the one this window offered", () => {
    const own = { columns: 120, rows: 40 }
    expect(sizedElsewhere({ columns: 45, rows: 30 }, own)).toBe(true)
    expect(sizedElsewhere({ ...own }, own)).toBe(false)
    expect(sizedElsewhere(own, null)).toBe(false) // nothing offered yet
    expect(sizedElsewhere(null, own)).toBe(false)
  })

  test("terminal text joins soft-wrapped rows and trims trailing spaces", () => {
    const pad = (s: string) => s.padEnd(4, " ")
    const history = [pad("old"), "abcd", pad("ef")] // oldest first; "abcd" wraps into "ef"
    const screen = [pad("$ x"), pad("")]
    const cell = (s: string, col: number) => ({ char: s.codePointAt(col) ?? 0, fg: 0, bg: 0, flags: 0 })
    const core = {
      getScrollbackCount: () => history.length,
      getScrollbackLineLen: (offset: number) => history[history.length - 1 - offset].length,
      getScrollbackCell: (offset: number, col: number) => cell(history[history.length - 1 - offset], col),
      getScrollbackRowMetadata: (offset: number) => ({
        wrapsToNext: history.length - 1 - offset === 1,
        continuesPrevious: false,
      }),
      getRows: () => screen.length,
      getCols: () => 4,
      getCell: (row: number, col: number) => cell(screen[row], col),
      getRowMetadata: () => ({ wrapsToNext: false, continuesPrevious: false }),
    }
    expect(terminalText(core)).toBe("old\nabcdef\n$ x\n")
  })
})

describe("size", () => {
  const screen = (text: string) => new TextEncoder().encode(text)

  test("a screen names the size it is drawn for", () => {
    expect(screenSize(screen("\x1b[8;41;173t$ "))).toEqual({ columns: 173, rows: 41 })
    for (const other of ["$ ", "", "\x1b[8;201;80t", "\x1b[8;24;501t", "x\x1b[8;24;80t"])
      expect(screenSize(screen(other))).toBeNull()
    expect(screenSize(undefined)).toBeNull()
  })

  test("only another owner or typing window can hold the size", () => {
    const one = (attachment_id: string, role: string) => ({ attachment_id, role })
    expect(onlyWindow(undefined)).toBe(false)
    expect(onlyWindow([])).toBe(true)
    expect(onlyWindow([one("attachment_a", "owner"), one("agent_b", "owner"), one("attachment_c", "viewer")])).toBe(
      true,
    )
    expect(onlyWindow([one("attachment_a", "owner"), one("attachment_b", "interactive")])).toBe(false)
  })
})
