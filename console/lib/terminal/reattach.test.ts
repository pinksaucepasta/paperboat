import { describe, expect, test } from "bun:test"
import { applyAttachedScreen, attachOutcome, terminalText } from "./reattach"

describe("reattach", () => {
  test("a resumed reattach keeps the screen and counts as a replay; a gap fallback resets and counts a gap", () => {
    expect(attachOutcome({ resumed: true })).toEqual({ keepScreen: true, replay: true, gap: false })
    expect(attachOutcome({ gap: true })).toEqual({ keepScreen: false, replay: false, gap: true })
    expect(attachOutcome({})).toEqual({ keepScreen: false, replay: false, gap: false })
  })

  test("a resumed reattach keeps the screen; a fresh or gap attach resets to the host's screen at its boundary", () => {
    const resets: [string, string][] = []
    const reset = (screen: Uint8Array, sequence: string) => resets.push([new TextDecoder().decode(screen), sequence])
    applyAttachedScreen({ resumed: true, screen: new Uint8Array(), screen_sequence: "90" }, reset)
    expect(resets).toEqual([])
    applyAttachedScreen(
      { gap: true, screen: new TextEncoder().encode("$ \r\n[gap]"), screen_sequence: "120" } as never,
      reset,
    )
    applyAttachedScreen({ screen: new TextEncoder().encode("$ "), screen_sequence: "7" }, reset)
    expect(resets).toEqual([
      ["$ \r\n[gap]", "120"],
      ["$ ", "7"],
    ])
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
