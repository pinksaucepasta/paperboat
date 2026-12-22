import { describe, expect, test } from "bun:test"
import { readFileSync } from "node:fs"
import { loadGhosttyCores, resizeAsConpty } from "./ghostty-core"
import { terminalText } from "./reattach"

const cores = await loadGhosttyCores(new URL("../../public/terminal/ghostty-vt-0.6.1.wasm", import.meta.url).href)

/** Replays what ConPTY printed while its size changed (the recordings of cli/internal/hostruntime/session) and returns the lines left. */
function linesLeft(recording: string, windows: boolean) {
  const core = resizeAsConpty(cores({ scrollbackLimit: 65536 }), () => windows)
  core.init(47, 30)
  const file = new URL(`../../../cli/internal/hostruntime/session/testdata/conpty/${recording}.txt`, import.meta.url)
  let started = false
  for (const step of readFileSync(file, "utf8").split("\n")) {
    const [kind, ...values] = step.split(" ")
    if (kind === "out") core.writeRaw(Buffer.from(values[0], "hex"))
    if (kind === "size" && started) core.resize(Number(values[0]), Number(values[1]))
    if (kind === "size") started = true
  }
  const lines = terminalText(core)
    .split("\n")
    .filter((line) => /^line \d+$/.test(line))
  core.dispose()
  return lines
}

const upTo = (count: number) => Array.from({ length: count }, (_, i) => `line ${i + 1}`)

describe("a Windows machine's screen that shrinks and grows", () => {
  for (const [recording, count] of [
    ["powershell-many", 60],
    ["powershell-mid", 18],
    ["powershell-slide", 60],
    ["cmd-rotate", 60],
  ] as const)
    test(`${recording}: every line is there once`, () => {
      expect(linesLeft(recording, true)).toEqual(upTo(count))
    })

  test("another machine's screen takes its rows back from scrollback", () => {
    const core = resizeAsConpty(cores({ scrollbackLimit: 65536 }), () => false)
    core.init(47, 30)
    core.writeString(upTo(60).join("\r\n"))
    const before = core.getScrollbackCount()
    core.resize(47, 13)
    core.resize(47, 30)
    expect(core.getScrollbackCount()).toBe(before)
    core.dispose()
  })
})
