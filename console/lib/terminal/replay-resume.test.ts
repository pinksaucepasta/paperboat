import { describe, expect, test } from "bun:test"
import { keepsScreenOnAttach, placeOutput } from "@/lib/terminal/replay-resume"

const enc = new TextEncoder()
const dec = new TextDecoder()

// A page drawing output events by sequence, as use-terminal-connection does.
function page() {
  let shown: string | null = null
  let screen = ""
  let gaps = 0
  return {
    attach(resync: boolean, replayFrom: string, screenText: string, screenSequence: string) {
      if (shown !== null && keepsScreenOnAttach(resync, shown, replayFrom)) return "kept"
      screen = screenText
      shown = screenSequence
      return "reset"
    },
    output(start: number, text: string) {
      const placed = placeOutput(shown, String(start), String(start + text.length), enc.encode(text))
      if (placed.kind === "gap") gaps++
      if (placed.kind !== "draw") return
      screen += dec.decode(placed.data)
      shown = String(start + text.length)
    },
    get screen() {
      return screen
    },
    get gaps() {
      return gaps
    },
  }
}

describe("terminal reattach replay", () => {
  test("a drop mid-output replays the missed output once, in order, on the same screen", () => {
    const p = page()
    p.attach(false, "0", "$ ", "0")
    p.output(0, "line-1\n")
    p.output(7, "line-2\n") // the socket drops here; line-3 and line-4 print during the gap
    // The reconnect asks from the last acknowledged sequence (behind what is shown): the replay overlaps.
    expect(p.attach(false, "7", "<fresh snapshot>", "28")).toBe("kept")
    p.output(7, "line-2\n")
    p.output(14, "line-3\n")
    p.output(21, "line-4\n")
    p.output(18, "e-3\nline-4\nline-5\n") // a frame straddling what is shown
    expect(p.screen).toBe("$ line-1\nline-2\nline-3\nline-4\nline-5\n")
    expect(p.gaps).toBe(0)
  })

  test("a replay that starts past the page (output left the history) resets to the screen with the gap marker", () => {
    const p = page()
    p.attach(false, "0", "", "0")
    p.output(0, "old\n")
    expect(p.attach(false, "5000", "[gap]now$ ", "6000")).toBe("reset")
    expect(p.screen).toBe("[gap]now$ ")
  })

  test("a resync on the same connection always resets to the host's screen", () => {
    expect(keepsScreenOnAttach(true, "10", "5")).toBe(false)
    expect(keepsScreenOnAttach(false, "10", undefined)).toBe(false)
    expect(keepsScreenOnAttach(false, "10", "10")).toBe(true)
  })

  test("output past what is shown is a gap, never drawn", () => {
    expect(placeOutput("10", "12", "15", enc.encode("abc")).kind).toBe("gap")
    expect(placeOutput("10", "5", "10", enc.encode("abcde")).kind).toBe("seen")
  })
})
