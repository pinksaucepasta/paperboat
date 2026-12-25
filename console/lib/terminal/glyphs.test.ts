import { readFileSync } from "node:fs"
import { expect, test } from "bun:test"
import { cellStyles, fontLine, glyphStyle, terminalGlyph, type Cell } from "./glyphs"

// 14 px at pixel ratios 1, 1.25, 1.5, 2 and 2.625, and small and odd cells.
const cells: Cell[] = [
  [8, 18, 1],
  [11, 23, 1],
  [13, 28, 2],
  [17, 37, 2],
  [22, 49, 2],
  [9, 24, 1],
  [5, 13, 1],
].map(([w, h, line]) => ({ w, h, line }))
const code = (text: string) => text.codePointAt(0)!
const range = (from: number, to: number) => Array.from({ length: to - from + 1 }, (_, i) => from + i)
const drawn = range(0x2300, 0x1fbaf).filter((c) => terminalGlyph(c, cells[0]))

/** Every pixel of a character made of rectangles, in quarters of its colour. */
function pixels(character: string | number, cell: Cell): number[][] {
  const glyph = terminalGlyph(typeof character === "number" ? character : code(character), cell)
  if (!glyph || !("rects" in glyph)) throw new Error(`${character} is not made of rectangles`)
  const rows = Array.from({ length: cell.h }, () => new Array<number>(cell.w).fill(0))
  for (const [l, t, r, b, quarters] of glyph.rects) {
    if (![l, t, r, b].every(Number.isInteger) || l < 0 || t < 0 || r > cell.w || b > cell.h)
      throw new Error(`${character} is off the cell's pixels`)
    for (let y = t; y < b; y++) for (let x = l; x < r; x++) rows[y][x] = quarters
  }
  return rows
}
const column = (rows: number[][], x: number) => rows.map((row) => row[x])

test("the characters that are drawn, each with its own shape", () => {
  expect(drawn.length).toBe(160 + 256 + 16 + 175 + 7 + 4) // as in the app (TerminalGlyphsTest.kt)
  const shapes = new Map<string, number>()
  for (const c of drawn) {
    if ((c >= 0xe0b8 && c <= 0xe0bf) || c === 0x1fb90) continue // drawn like others by design
    const shape = JSON.stringify(terminalGlyph(c, { w: 19, h: 48, line: 2 }))
    expect(shape, c.toString(16)).not.toContain("NaN")
    expect([c.toString(16), shapes.get(shape)]).toEqual([c.toString(16), undefined])
    shapes.set(shape, c)
  }
  for (const text of ["a", " ", "é", "漢", "→", "←", "❯", "\u25a0", "\ue0a0"])
    expect(terminalGlyph(code(text), cells[0]), text).toBeNull()
})

test("lines, blocks and Braille are on whole pixels inside the cell", () => {
  const straight = drawn.filter(
    (c) =>
      !(c >= 0x256d && c <= 0x2573) &&
      (c <= 0x259f || (c >= 0x2800 && c <= 0x28ff) || (c >= 0x1fb00 && c <= 0x1fb3b) || (c >= 0x1fb70 && c <= 0x1fb97)),
  )
  for (const cell of cells) for (const c of straight) if (c > 0x23ff) pixels(c, cell)
})

test("neighbours meet", () => {
  for (const cell of cells) {
    const horizontal = column(pixels("─", cell), 0)
    const vertical = pixels("│", cell)[0]
    for (const text of "├┌└┬┴┼╶╓╟╫") expect(column(pixels(text, cell), cell.w - 1), text).toEqual(horizontal)
    for (const text of "┤┐┘┬┴┼╴") expect(column(pixels(text, cell), 0), text).toEqual(horizontal)
    for (const text of "┌┐┬├┼╷╒╤╪") expect(pixels(text, cell)[cell.h - 1], text).toEqual(vertical)
    for (const text of "└┘┴┤┼╵") expect(pixels(text, cell)[0], text).toEqual(vertical)
    for (const text of "╠╔╚╬╞")
      expect(column(pixels(text, cell), cell.w - 1), text).toEqual(column(pixels("═", cell), 0))
    for (const text of "╦╔╗╬╥") expect(pixels(text, cell)[cell.h - 1], text).toEqual(pixels("║", cell)[0])
    // Two halves fill the cell; of an odd size both have the middle pixel, as in Ghostty.
    for (const [one, other] of ["▀▄", "▌▐", "▘▟", "▝▙", "▖▜", "▗▛", "▚▞", "▔▇"]) {
      const rest = pixels(other, cell)
      expect(
        pixels(one, cell).every((row, y) => row.every((quarters, x) => Math.max(quarters, rest[y][x]) === 4)),
        one + other,
      ).toBe(true)
    }
  }
})

test("lines are as thick as the font says", () => {
  const font = readFileSync(
    new URL("../../../mobile/android/app/src/main/assets/fonts/JetBrainsMono-Regular.ttf", import.meta.url),
  )
  const post = range(0, font.readUInt16BE(4) - 1)
    .map((i) => 12 + 16 * i)
    .find((at) => font.toString("latin1", at, at + 4) === "post")!
  expect(font.readInt16BE(font.readUInt32BE(post + 8) + 10) / 1000).toBe(fontLine)
  for (const line of [1, 2, 3, 4]) {
    const thick = (text: string) => column(pixels(text, { w: 22, h: 48, line }), 5).filter(Boolean).length
    expect([thick("─"), thick("━"), thick("═")]).toEqual([line, 2 * line, 2 * line])
  }
})

test("a part at the edge covers the cell at any pixel ratio", () => {
  // 11 device pixels are 8.8 CSS pixels, of which the browser keeps 8.797: the block reaches past them and is clipped.
  expect(glyphStyle(terminalGlyph(code("█"), cells[1])!, cells[1], 1.25).style).toContain(
    "background-size:9.609375px 19.203125px",
  )
  expect(glyphStyle(terminalGlyph(code("▌"), cells[1])!, cells[1], 1.25).style).toContain(
    "background-size:4.8125px 19.203125px",
  )
})

test("a style keeps no character that would end the attribute", () => {
  for (const c of drawn)
    expect(glyphStyle(terminalGlyph(c, cells[2])!, cells[2], 1.5).style, c.toString(16)).not.toMatch(/["<>&]/)
})

test("a sign wider than its room is made to fit, and a drawn one follows the cell", () => {
  let dpr = 2
  const style = cellStyles(
    14,
    (text) => ({ "⟵": 14, "✔": 8 })[text] ?? 8,
    () => dpr,
  )
  expect(style("⟵", 1, 8.5, 18.5)).toEqual({ className: "", style: "font-size:0.607em;" })
  expect(style("⟵", 2, 8.5, 18.5)).toBeNull()
  expect(style("✔", 2, 8.5, 18.5)?.style).toBe("font-variant-emoji:text;")
  expect(style("✔\ufe0f", 2, 8.5, 18.5)).toBeNull()
  expect(style("é", 1, 8.5, 18.5)).toBeNull()
  expect(style("▀", 1, 8.5, 18.5)?.style).toContain("background-size:9px 9.5px")
  dpr = 1
  expect(style("▀", 1, 8, 18)?.style).toContain("background-size:9px 9px")
  dpr = 1.5
  expect(style("▀", 1, 13 / 1.5, 28 / 1.5)?.style).toContain("background-size:9.34375px 9.34375px")
})
