/**
 * The terminal's characters that must meet their neighbours, drawn on the cell's own device pixels instead of from a font:
 * box drawing, blocks, Braille, Powerline and the block shapes of Symbols for Legacy Computing. The rules are Ghostty's
 * (src/font/sprite/draw) and the app draws them the same way (TerminalGlyphs.kt). The media signs 23F4-23FA are ours:
 * neither JetBrains Mono nor most systems have them.
 */

/** A cell and the thickness of a light line, in device pixels. */
export type Cell = { w: number; h: number; line: number }
/** left, top, right, bottom in device pixels, and the quarters of the colour (4 is all of it). */
export type Rect = [number, number, number, number, number]
/** Rectangles, or an SVG path that is filled, or drawn as a line. */
export type Glyph = { rects: Rect[] } | { path: string; line?: number; quarters?: number }

/** JetBrains Mono's underline (its post table) in em, which is how thick Ghostty draws a light line. */
export const fontLine = 0.05

/** U+2500-257F: how heavy each line's up, right, down and left arm is (0 none, 1 light, 2 heavy, 3 double). */
const boxes = (
  "0101 0202 1010 2020 .... .... .... .... .... .... .... .... 0110 0210 0120 0220 0011 0012 0021 0022 1100 1200 2100 2200 " +
  "1001 1002 2001 2002 1110 1210 2110 1120 2120 2210 1220 2220 1011 1012 2011 1021 2021 2012 1022 2022 0111 0112 0211 0212 " +
  "0121 0122 0221 0222 1101 1102 1201 1202 2101 2102 2201 2202 1111 1112 1211 1212 2111 1121 2121 2112 2211 1122 1221 2212 " +
  "1222 2122 2221 2222 .... .... .... .... 0303 3030 0310 0130 0330 0013 0031 0033 1300 3100 3300 1003 3001 3003 1310 3130 " +
  "3330 1013 3031 3033 0313 0131 0333 1303 3101 3303 1313 3131 3333 .... .... .... .... .... .... .... 0001 1000 0100 0010 " +
  "0002 2000 0200 0020 0201 1020 0102 2010"
).split(" ")

/** U+2596-259F: the filled quarters, 1 upper left, 2 upper right, 4 lower left, 8 lower right. */
const quadrants = [4, 8, 1, 13, 9, 7, 11, 2, 6, 14]

/** U+25E2-25E5, and U+1FB3C-1FB6F: the corners of each shape, x in halves and y in sixths of the cell. */
const corners = ["202606", "000626", "002006", "002026"]
const wedges = (
  "040616 040626 020616 020626 000616 0210202606 02202606 0410202606 04202606 06102026 04222606 162426 062426 162226 062226 " +
  "162026 1000062622 00062622 1000062624 00062624 10000626 02062624 0416262000 04262000 0216262000 02262000 00162620 020010 " +
  "020020 040010 040020 060010 04002022 1606002024 06002024 1606002022 06002022 16060020 102022 002022 102024 002024 102026 " +
  "02242000 0020260613 0013202606 0020132606 0020261306 001306 002013 202613 062613"
).split(" ")

/** U+1FB7C-1FB97 without the shades: rectangles as left, top, right, bottom in eighths of the cell. */
const eighthRects: Record<number, string> = {
  0x1fb7c: "0018 0788",
  0x1fb7d: "0018 0081",
  0x1fb7e: "7088 0081",
  0x1fb7f: "7088 0788",
  0x1fb80: "0081 0788",
  0x1fb81: "0081 0283 0485 0788",
  0x1fb95: "0022 4062 2244 6284 0426 4466 2648 6688",
  0x1fb96: "2042 6082 0224 4264 2446 6486 0628 4668",
  0x1fb97: "0284 0688",
}

/** U+1FBA0-1FBAE: lines through points, x and y in halves of the cell. */
const diagonals = (
  "10,01 10,21 01,12 21,12 10,01,12 10,21,12 01,12,21 01,10,21 10,01/21,12 10,21/01,12 " +
  "10,21,12,01 10,01,12,21 01,10,21,12 21,10,01,12 10,21,12,01,10"
).split(" ")

/** The middle of a capital letter from the cell's top: 1.02 em to the baseline less half of 0.73 em, of 1.32 em. */
const mediaMiddle = 0.496

const between = (code: number, from: number, to: number) => code >= from && code <= to
const digits = (text: string) => [...text].map(Number)

/** Where part `part` of `parts` begins and ends: two halves of an odd size overlap by a pixel and never leave one open. */
const from = (part: number, parts: number, size: number) => size - Math.round(((parts - part) * size) / parts)
const to = (part: number, parts: number, size: number) => Math.round((part * size) / parts)

/** The glyph of a character, or null when a font draws it. */
export function terminalGlyph(code: number, { w, h, line }: Cell): Glyph | null {
  const rects: Rect[] = []
  const rect = (l: number, t: number, r: number, b: number, quarters = 4) => void rects.push([l, t, r, b, quarters])
  /** A part of the cell in eighths, never less than a pixel. */
  const eighths = (l: number, t: number, r: number, b: number, quarters = 4) => {
    const x = Math.min(from(l, 8, w), w - 1)
    const y = Math.min(from(t, 8, h), h - 1)
    rect(x, y, Math.max(x + 1, to(r, 8, w)), Math.max(y + 1, to(b, 8, h)), quarters)
  }
  const cells = (columns: number, rows: number, filled: number) => {
    for (let bit = 0; bit < columns * rows; bit++) {
      if (!((filled >> bit) & 1)) continue
      const [x, y] = [bit % columns, Math.floor(bit / columns)]
      rect(from(x, columns, w), from(y, rows, h), to(x + 1, columns, w), to(y + 1, rows, h))
    }
  }
  const polygon = (points: string): string => {
    const all = digits(points)
    let path = ""
    for (let i = 0; i < all.length; i += 2)
      path += `${i ? "L" : "M"}${Math.round((all[i] * w) / 2)} ${Math.round((all[i + 1] * h) / 6)}`
    return `${path}Z`
  }
  const middleX = Math.floor((w - line) / 2) + line / 2
  const middleY = Math.floor((h - line) / 2) + line / 2
  const polyline = (points: string) =>
    points
      .split(",")
      .map(digits)
      .map(([x, y], i) => `${i ? "L" : "M"}${[0, middleX, w][x]} ${[0, middleY, h][y]}`)
      .join("")

  if (between(code, 0x2504, 0x250b))
    dashes(rect, code < 0x2508 ? 3 : 4, line * (1 + (code % 2)), (code & 2) !== 0, Math.max(4, line), w, h)
  else if (between(code, 0x254c, 0x254f))
    dashes(rect, 2, line * (1 + (code % 2)), (code & 2) !== 0, line * (1 + (code % 2)), w, h)
  else if (between(code, 0x256d, 0x2570)) {
    const right = code === 0x256d || code === 0x2570
    const down = code < 0x256f
    const radius = Math.min(w, h) / 2
    const [x, y] = [right ? radius : -radius, down ? radius : -radius]
    const curve = `C${middleX} ${middleY + y / 4} ${middleX + x / 4} ${middleY} ${middleX + x} ${middleY}`
    return { path: `M${middleX} ${down ? h : 0}L${middleX} ${middleY + y}${curve}L${right ? w : 0} ${middleY}`, line }
  } else if (code === 0x2571 || code === 0xe0bb || code === 0xe0bd) return { path: `M${w} 0L0 ${h}`, line }
  else if (code === 0x2572 || code === 0xe0b9 || code === 0xe0bf) return { path: `M0 0L${w} ${h}`, line }
  else if (code === 0x2573) return { path: `M${w} 0L0 ${h}M0 0L${w} ${h}`, line }
  else if (between(code, 0x2500, 0x257f)) box(rect, boxes[code - 0x2500], line, w, h)
  else if (code === 0x2580) eighths(0, 0, 8, 4)
  else if (between(code, 0x2581, 0x2588)) eighths(0, 0x2588 - code, 8, 8)
  else if (between(code, 0x2589, 0x258f)) eighths(0, 0, 0x2590 - code, 8)
  else if (code === 0x2590) eighths(4, 0, 8, 8)
  else if (between(code, 0x2591, 0x2593)) eighths(0, 0, 8, 8, code - 0x2590)
  else if (code === 0x2594) eighths(0, 0, 8, 1)
  else if (code === 0x2595) eighths(7, 0, 8, 8)
  else if (between(code, 0x2596, 0x259f)) cells(2, 2, quadrants[code - 0x2596])
  else if (between(code, 0x25e2, 0x25e5)) return { path: polygon(corners[code - 0x25e2]) }
  else if (between(code, 0x23f4, 0x23fa)) return media(code, w, h)
  else if (between(code, 0x2800, 0x28ff)) braille(rect, code - 0x2800, w, h)
  else if (between(code, 0xe0b0, 0xe0b7)) return powerline(code - 0xe0b0, line, w, h)
  else if (between(code, 0xe0b8, 0xe0be)) return { path: polygon(corners[[1, 0, 2, 3][(code - 0xe0b8) / 2]]) }
  // The left (21) and right (42) half are block elements, so the code points skip them.
  else if (between(code, 0x1fb00, 0x1fb3b))
    cells(2, 3, code - 0x1faff + (code >= 0x1fb14 ? 1 : 0) + (code >= 0x1fb28 ? 1 : 0))
  else if (between(code, 0x1fb3c, 0x1fb6f)) return { path: polygon(wedges[code - 0x1fb3c]) }
  else if (between(code, 0x1fb70, 0x1fb75)) eighths(code - 0x1fb6f, 0, code - 0x1fb6e, 8)
  else if (between(code, 0x1fb76, 0x1fb7b)) eighths(0, code - 0x1fb75, 8, code - 0x1fb74)
  else if (eighthRects[code]) for (const [l, t, r, b] of eighthRects[code].split(" ").map(digits)) eighths(l, t, r, b)
  else if (between(code, 0x1fb82, 0x1fb83)) eighths(0, 0, 8, code - 0x1fb80)
  else if (between(code, 0x1fb84, 0x1fb86)) eighths(0, 0, 8, code - 0x1fb7f)
  else if (between(code, 0x1fb87, 0x1fb88)) eighths(0x1fb8d - code, 0, 8, 8)
  else if (between(code, 0x1fb89, 0x1fb8b)) eighths(0x1fb8c - code, 0, 8, 8)
  else if (code === 0x1fb8c) eighths(0, 0, 4, 8, 2)
  else if (code === 0x1fb8d) eighths(4, 0, 8, 8, 2)
  else if (code === 0x1fb8e) eighths(0, 0, 8, 4, 2)
  else if (code === 0x1fb8f) eighths(0, 4, 8, 8, 2)
  else if (code === 0x1fb90) eighths(0, 0, 8, 8, 2)
  else if (code === 0x1fb91) {
    eighths(0, 0, 8, 4)
    eighths(0, 4, 8, 8, 2)
  } else if (code === 0x1fb92) {
    eighths(0, 4, 8, 8)
    eighths(0, 0, 8, 4, 2)
  } else if (code === 0x1fb94) {
    eighths(4, 0, 8, 8)
    eighths(0, 0, 4, 8, 2)
  } else if (code === 0x1fb98 || code === 0x1fb99) {
    let path = ""
    for (let y = -h; y <= h; y += h / 4) path += code === 0x1fb98 ? `M0 ${y}L${w} ${y + h}` : `M${w} ${y}L0 ${y + h}`
    return { path, line }
  } else if (code === 0x1fb9a) return { path: polygon("002013") + polygon("062613") }
  else if (code === 0x1fb9b) return { path: polygon("001306") + polygon("202613") }
  else if (between(code, 0x1fb9c, 0x1fb9f))
    return { path: polygon(["002006", "002026", "202606", "002606"][code - 0x1fb9c]), quarters: 2 }
  else if (between(code, 0x1fba0, 0x1fbae))
    return { path: diagonals[code - 0x1fba0].split("/").map(polyline).join(""), line }
  else if (code === 0x1fbaf) {
    box(rect, "0101", line, w, h)
    const x = Math.floor((w - line) / 2)
    rect(x, Math.round(h * 0.35), x + line, Math.round(h * 0.65))
  } else return null
  return { rects }
}

type Draw = (l: number, t: number, r: number, b: number) => void

/** Each dash with its gap, the left-over pixels in the first dashes (Ghostty box.zig dashHorizontal, dashVertical). */
function dashes(rect: Draw, count: number, thickness: number, vertical: boolean, wanted: number, w: number, h: number) {
  const length = vertical ? h : w
  const at = Math.floor(((vertical ? w : h) - thickness) / 2)
  const gap = Math.min(wanted, Math.floor(length / (2 * count)))
  const dash = Math.floor(length / count) - gap
  let start = vertical ? 0 : Math.floor(gap / 2)
  for (let i = 0; i < count; i++) {
    const end = start + dash + (i < length % count ? 1 : 0)
    if (vertical) rect(at, start, at + thickness, end)
    else rect(start, at, end, at + thickness)
    start = end + gap
  }
}

/** Four arms that end where the lines they meet do, so corners are filled and double lines stay open inside. */
function box(rect: Draw, arms: string, line: number, w: number, h: number) {
  const [up, right, down, left] = arms
  const heavy = 2 * line
  const [l, t, hl, ht] = [(w - line) / 2, (h - line) / 2, (w - heavy) / 2, (h - heavy) / 2].map(Math.floor)
  /** Where `arm` ends: at the near or far side of a light crossing line, or at the far side of a heavy or double one. */
  const joint = (
    arm: string,
    opposite: string,
    side: string,
    other: string,
    near: number,
    far: number,
    wide: number,
    double: number,
  ) => {
    if (side === "2" || other === "2") return wide
    if (side !== other || arm === opposite) return side === "3" || other === "3" ? double : far
    return side === "0" ? far : near
  }
  const upEnd = joint(up, down, left, right, t, t + line, ht + heavy, t + 2 * line)
  const downStart = joint(down, up, left, right, t + line, t, ht, t - line)
  const leftEnd = joint(left, right, up, down, l, l + line, hl + heavy, l + 2 * line)
  const rightStart = joint(right, left, up, down, l + line, l, hl, l - line)
  if (up === "1") rect(l, 0, l + line, upEnd)
  if (up === "2") rect(hl, 0, hl + heavy, upEnd)
  if (up === "3") {
    rect(l - line, 0, l, left === "3" ? t : upEnd)
    rect(l + line, 0, l + 2 * line, right === "3" ? t : upEnd)
  }
  if (down === "1") rect(l, downStart, l + line, h)
  if (down === "2") rect(hl, downStart, hl + heavy, h)
  if (down === "3") {
    rect(l - line, left === "3" ? t + line : downStart, l, h)
    rect(l + line, right === "3" ? t + line : downStart, l + 2 * line, h)
  }
  if (left === "1") rect(0, t, leftEnd, t + line)
  if (left === "2") rect(0, ht, leftEnd, ht + heavy)
  if (left === "3") {
    rect(0, t - line, up === "3" ? l : leftEnd, t)
    rect(0, t + line, down === "3" ? l : leftEnd, t + 2 * line)
  }
  if (right === "1") rect(rightStart, t, w, t + line)
  if (right === "2") rect(rightStart, ht, w, ht + heavy)
  if (right === "3") {
    rect(up === "3" ? l + line : rightStart, t - line, w, t)
    rect(down === "3" ? l + line : rightStart, t + line, w, t + 2 * line)
  }
}

/** Two columns of four dots, spread as evenly as whole pixels allow (Ghostty braille.zig). */
function braille(rect: Draw, dots: number, w: number, h: number) {
  let [gapX, gapY] = [Math.floor(w / 4), Math.floor(h / 8)]
  let size = Math.min(gapX, gapY)
  let [marginX, marginY] = [Math.floor(gapX / 2), Math.floor(gapY / 2)]
  let restX = w - 2 * marginX - gapX - 2 * size
  let restY = h - 2 * marginY - 3 * gapY - 4 * size
  if (restX >= 2 && restY >= 4 && size === 0) {
    size += 1
    restX -= 2
    restY -= 4
  }
  if (restX >= 2 && marginX === 0) {
    marginX = 1
    restX -= 2
  }
  if (restY >= 2 && marginY === 0) {
    marginY = 1
    restY -= 2
  }
  if (restX >= 1) {
    gapX += 1
    restX -= 1
  }
  if (restY >= 3) {
    gapY += 1
    restY -= 3
  }
  if (restX >= 2) {
    marginX += 1
    restX -= 2
  }
  if (restY >= 2) {
    marginY += 1
    restY -= 2
  }
  if (restX >= 2 && restY >= 4) size += 1
  for (let bit = 0; bit < 8; bit++) {
    if (!((dots >> bit) & 1)) continue
    // Dots 1-3 and 4-6 go down the two columns; 7 and 8 were added below them.
    const [column, row] = bit < 6 ? [Math.floor(bit / 3), bit % 3] : [bit - 6, 3]
    const [x, y] = [marginX + column * (size + gapX), marginY + row * (size + gapY)]
    rect(x, y, x + size, y + size)
  }
}

/** ⏴⏵⏶⏷⏸⏹⏺ in a square as wide as the cell, in the middle of the capitals. */
function media(code: number, w: number, h: number): Glyph {
  const l = Math.max(1, Math.floor(w / 12))
  const size = w - 2 * l
  const t = Math.round(h * mediaMiddle) - Math.floor(size / 2)
  const [r, b, half] = [l + size, t + size, size / 2]
  if (code === 0x23f4) return { path: `M${r} ${t}L${r} ${b}L${l} ${t + half}Z` }
  if (code === 0x23f5) return { path: `M${l} ${t}L${l} ${b}L${r} ${t + half}Z` }
  if (code === 0x23f6) return { path: `M${l} ${b}L${r} ${b}L${l + half} ${t}Z` }
  if (code === 0x23f7) return { path: `M${l} ${t}L${r} ${t}L${l + half} ${b}Z` }
  const bar = Math.max(1, Math.floor(size / 3))
  if (code === 0x23f8)
    return {
      rects: [
        [l, t, l + bar, b, 4],
        [r - bar, t, r, b, 4],
      ],
    }
  if (code === 0x23f9) return { rects: [[l, t, r, b, 4]] }
  return { path: `M${l} ${t + half}a${half} ${half} 0 1 0 ${size} 0a${half} ${half} 0 1 0 ${-size} 0Z` }
}

/** A triangle, its outline, a half circle and its outline, each pointing right and then left. */
function powerline(index: number, line: number, w: number, h: number): Glyph {
  const outline = index % 2 === 1
  const inset = outline ? line / 2 : 0
  const x = (value: number) => (index & 2 ? w - value : value)
  const path =
    index < 4
      ? `M${x(0)} 0L${x(w - 2 * inset)} ${h / 2}L${x(0)} ${h}`
      : `M${x(0)} ${inset}A${w - inset} ${h / 2 - inset} 0 0 ${index & 2 ? 0 : 1} ${x(0)} ${h - inset}`
  return outline ? { path, line } : { path: `${path}Z` }
}

/** What the renderer adds to a character's cell; `term-sign` is a drawn one whose shape is a mask (globals.css). */
export type CellStyle = { className: string; style: string }

/** A browser lays out in 1/64 CSS pixels and cuts the rest off: rounded up, a third of a pixel is still the right device pixel. */
const px = (device: number, dpr: number) => `${Math.ceil((device / dpr) * 64 - 1e-6) / 64}px`

/** A glyph as CSS in the cell's own text colour. A part at the right or lower edge reaches a pixel past it and is clipped. */
export function glyphStyle(glyph: Glyph, { w, h }: Cell, dpr: number): CellStyle {
  if ("path" in glyph) {
    const paint = glyph.line
      ? `fill="none" stroke="#000" stroke-width="${glyph.line}" stroke-linecap="square" stroke-miterlimit="10" `
      : ""
    const svg =
      `<svg xmlns="http://www.w3.org/2000/svg" width="${w}" height="${h}" viewBox="0 0 ${w} ${h}">` +
      `<path d="${glyph.path}" ${paint}opacity="${(glyph.quarters ?? 4) / 4}"/></svg>`
    const url = `url('data:image/svg+xml,${encodeURIComponent(svg)}')`
    return { className: "term-box term-sign", style: `--term-sign:${url} 0 0/${px(w, dpr)} ${px(h, dpr)} no-repeat;` }
  }
  if (!glyph.rects.length) return { className: "term-box", style: "" }
  const color = (quarters: number) =>
    quarters === 4 ? "currentColor" : `color-mix(in srgb,currentColor ${quarters * 25}%,transparent)`
  const layers = glyph.rects.map(([l, t, r, b, quarters]) => {
    const size = `${px(r - l + (r === w ? 1 : 0), dpr)} ${px(b - t + (b === h ? 1 : 0), dpr)}`
    return {
      image: `linear-gradient(${color(quarters)},${color(quarters)})`,
      position: `${px(l, dpr)} ${px(t, dpr)}`,
      size,
    }
  })
  const list = (key: "image" | "position" | "size") =>
    `background-${key}:${layers.map((layer) => layer[key]).join(",")};`
  return {
    className: "term-box",
    style: `${list("image")}${list("position")}${list("size")}background-repeat:no-repeat;`,
  }
}

/** How a terminal draws a character that is not plain ASCII, or null for the font's own. `room` is 2 when the next cell is blank. */
type StyleCell = (text: string, room: 1 | 2, width: number, height: number) => CellStyle | null

/** Loads what the terminal in `host` draws with. The answer is WTerm's `styleCell`. */
export async function loadTerminalGlyphs(host: HTMLElement): Promise<StyleCell> {
  // Before the first character: one measured in a stand-in font would keep the wrong size.
  await Promise.all(
    ["400", "700"].map((weight) => document.fonts.load(`${weight} 14px "JetBrains Mono Symbols"`, "←")),
  ).catch(() => {})
  const context = document.createElement("canvas").getContext("2d")
  const { fontFamily, fontSize } = getComputedStyle(host)
  if (context) context.font = `${fontSize} ${fontFamily}`
  const reach = (text: string) => context?.measureText(text).actualBoundingBoxRight ?? 0
  return cellStyles(parseFloat(fontSize), reach, () => window.devicePixelRatio)
}

/** `reach` is how far right of its start a character is drawn, in CSS pixels. */
export function cellStyles(em: number, reach: (text: string) => number, ratio: () => number): StyleCell {
  let size = ""
  const styles = new Map<string, CellStyle | null>()
  return (text, room, width, height) => {
    const dpr = ratio()
    const now = `${width} ${height} ${dpr}`
    if (now !== size || styles.size > 4096) styles.clear()
    size = now
    let style = styles.get(room + text)
    if (style === undefined) {
      const code = text.codePointAt(0)!
      const cell = { w: Math.round(width * dpr), h: Math.round(height * dpr), line: Math.ceil(fontLine * em * dpr) }
      const glyph = String.fromCodePoint(code) === text ? terminalGlyph(code, cell) : null
      style = glyph ? glyphStyle(glyph, cell, dpr) : fitted(text, reach(text), room * width, dpr)
      styles.set(room + text, style)
    }
    return style
  }
}

/** A character of another font that is wider than its room is made smaller (Ghostty src/renderer/cell.zig constraintWidth, size fit). */
function fitted(text: string, reach: number, most: number, dpr: number): CellStyle | null {
  // A check mark is text unless a program asks for the emoji.
  let style = /^\p{Emoji}$/u.test(text) && !/^\p{Emoji_Presentation}$/u.test(text) ? "font-variant-emoji:text;" : ""
  // A pixel over is only the rounding of the cell.
  if (reach > most + 1 / dpr) style += `font-size:${Math.floor((most / reach) * 1000) / 1000}em;`
  return style ? { className: "", style } : null
}
