import { describe, expect, test } from "bun:test"
import { attachOutcome, terminalText } from "./reattach"

describe("reattach", () => {
  test("a resumed reattach keeps the screen and counts as a replay; a gap fallback resets and counts a gap", () => {
    expect(attachOutcome({ resumed: true })).toEqual({ keepScreen: true, replay: true, gap: false })
    expect(attachOutcome({ gap: true })).toEqual({ keepScreen: false, replay: false, gap: true })
    // A resumed replay starting past the page's sequence keeps the screen but is a gap (marker, counter).
    expect(attachOutcome({ resumed: true, gap: true })).toEqual({ keepScreen: true, replay: true, gap: true })
    expect(attachOutcome({})).toEqual({ keepScreen: false, replay: false, gap: false })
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
