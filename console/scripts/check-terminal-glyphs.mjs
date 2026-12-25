// The console's terminal against Ghostty's rules, read from the pixels of a real browser at each pixel ratio: every line and block
// character is exactly its own pixels (lib/terminal/glyphs.ts), a filled screen has no seam, and a sign stays out of the next cell.
//   PW_CHROMIUM=<chromium> [PW_MODULE=<playwright-core index.mjs>] node scripts/check-terminal-glyphs.mjs
//   OUT=<dir> keeps the picture of each failure.
import { execFileSync } from "node:child_process"
import { copyFileSync, mkdtempSync, readFileSync, rmSync, writeFileSync } from "node:fs"
import { createServer } from "node:http"
import { tmpdir } from "node:os"
import { extname, join } from "node:path"
const { chromium } = await import(process.env.PW_MODULE ?? "playwright-core")
const root = new URL("..", import.meta.url).pathname

const site = mkdtempSync(join(tmpdir(), "terminal-glyphs-"))
execFileSync("bun", ["build", "scripts/terminal-glyphs-page.ts", "--outdir", site, "--target", "browser"], {
  cwd: root,
  stdio: ["ignore", "ignore", "inherit"],
})
copyFileSync(join(root, "public/terminal/ghostty-vt-0.6.1.wasm"), join(site, "ghostty.wasm"))
copyFileSync(
  join(
    root,
    "../packages/ui/node_modules/@fontsource-variable/jetbrains-mono/files/jetbrains-mono-latin-wght-normal.woff2",
  ),
  join(site, "latin.woff2"),
)
const rules = readFileSync(join(root, "../packages/ui/styles/globals.css"), "utf8").match(
  /^\.terminal-host\.wterm \{\n[^]*?^\}/m,
)[0]
writeFileSync(
  join(site, "index.html"),
  `<!doctype html><link rel=stylesheet href=/terminal-glyphs-page.css><style>
@font-face { font-family: "Mono Latin"; src: url(/latin.woff2); font-weight: 100 800 }
:root { --font-mono-latin: "Mono Latin" } body { margin: 7.3px; height: 90vh }
${rules}</style><body><script type=module src=/terminal-glyphs-page.js></script>`,
)
const types = {
  ".html": "text/html",
  ".js": "text/javascript",
  ".css": "text/css",
  ".wasm": "application/wasm",
  ".woff2": "font/woff2",
}
const server = createServer((request, response) => {
  const file = request.url === "/" ? "/index.html" : request.url
  try {
    response
      .setHeader("content-type", types[extname(file)] ?? "application/octet-stream")
      .end(readFileSync(join(site, file)))
  } catch {
    response.writeHead(404).end()
  }
})
await new Promise((resolve) => server.listen(0, "127.0.0.1", resolve))

const span = (from, to) => Array.from({ length: to - from + 1 }, (_, i) => from + i)
// Without the ones that are not made of rectangles (curves, slants), whose edges are soft.
const codes = [
  ...span(0x2500, 0x256c),
  ...span(0x2574, 0x259f),
  ...span(0x2800, 0x28ff),
  ...span(0x1fb00, 0x1fb3b),
  ...span(0x1fb70, 0x1fb8b),
]
const columns = 24
const lines = (rows) => rows.join("\r\n")
const grid = lines(
  Array.from({ length: Math.ceil(codes.length / columns) }, (_, r) =>
    String.fromCodePoint(...codes.slice(r * columns, (r + 1) * columns)),
  ),
)

let failed = 0
for (const deviceScaleFactor of [1, 1.25, 1.5, 2, 2.625]) {
  // The browser's own scale, as a screen has it: an emulated one rounds to CSS pixels, which no screen does.
  const args = [`--force-device-scale-factor=${deviceScaleFactor}`, "--window-size=1100,1200"]
  const browser = await chromium.launch({ executablePath: process.env.PW_CHROMIUM, args })
  const page = await (await browser.newContext({ viewport: null })).newPage()
  page.on("pageerror", (error) => (failed++, console.log(`FAIL  ${error.message}`)))
  await page.goto(`http://127.0.0.1:${server.address().port}/`)
  await page.waitForFunction(() => window.page)
  if ((await page.evaluate(() => devicePixelRatio)) !== deviceScaleFactor)
    throw new Error("the browser did not take the scale")
  /** Shows the text and runs `read(pixel, cell, input)` in the page; `pixel(x, y)` is the brightness from the first cell on. */
  const check = async (what, text, [cols, rows], fontSize, read, input) => {
    const cell = await page.evaluate((all) => window.page.show(...all), [text, cols, rows + 1, fontSize])
    const picture = (await page.screenshot()).toString("base64")
    const wrong = await page.evaluate(
      async ({ picture, cell, read, input }) => {
        const image = await createImageBitmap(await (await fetch(`data:image/png;base64,${picture}`)).blob())
        const context = new OffscreenCanvas(image.width, image.height).getContext("2d")
        context.drawImage(image, 0, 0)
        const { data } = context.getImageData(0, 0, image.width, image.height)
        const pixel = (x, y) => data[((cell.y + y) * image.width + cell.x + x) * 4 + 1]
        return new Function(`return (${read})`)()(pixel, cell, input)
      },
      { picture, cell, read: read.toString(), input },
    )
    if (wrong && process.env.OUT)
      writeFileSync(join(process.env.OUT, `failed-${failed}.png`), Buffer.from(picture, "base64"))
    if (wrong) failed++
    console.log(
      `${wrong ? "FAIL" : "PASS"}  ratio ${deviceScaleFactor}, ${fontSize} px: ${what}, cell ${cell.w}x${cell.h}${wrong ? `  (${wrong})` : ""}`,
    )
    return cell
  }
  const exact = (pixel, { w, h }, { codes, columns, line }) => {
    let wrong = 0
    let first = ""
    for (const [i, code] of codes.entries()) {
      const want = new Float32Array(w * h)
      for (const [l, t, r, b, quarters] of window.page.terminalGlyph(code, { w, h, line }).rects)
        for (let y = t; y < b; y++) want.fill(quarters / 4, y * w + l, y * w + r)
      const [left, top] = [(i % columns) * w, Math.floor(i / columns) * h]
      const bad = want.findIndex(
        (value, at) => Math.abs(pixel(left + (at % w), top + Math.floor(at / w)) - value * 255) > 3,
      )
      if (bad >= 0 && !wrong++) first = `U+${code.toString(16)} at ${bad % w},${Math.floor(bad / w)}`
    }
    return wrong && `${wrong} of ${codes.length} differ, first ${first}`
  }
  for (const fontSize of [11, 14, 15, 18]) {
    const input = { codes, columns, line: Math.ceil(0.05 * fontSize * deviceScaleFactor) }
    const size = [columns, Math.ceil(codes.length / columns)]
    await check("lines and blocks, default colours", grid, size, fontSize, exact, input)
    await check(
      "lines and blocks, own colours",
      `\x1b[38;2;255;255;255;48;2;0;0;0m${grid}`,
      size,
      fontSize,
      exact,
      input,
    )
  }
  const full = lines(new Array(40).fill("█".repeat(100)))
  await check("a filled screen has no seam", full, [100, 40], 14, (pixel, { w, h }) => {
    for (let y = 0; y < 40 * h - 2; y++)
      for (let x = 0; x < 100 * w - 2; x++) if (pixel(x, y) !== 255) return `dark at ${x},${y}`
  })
  const halves = lines(Array.from({ length: 40 }, (_, r) => (r % 2 ? "▀" : "█").repeat(100)))
  await check("rows meet", `\x1b[38;2;255;255;255;48;2;0;0;0m${halves}`, [100, 40], 14, (pixel, { w, h }) => {
    for (let r = 0; r < 39; r += 2)
      for (let y = r * h + 1; y < r * h + h + h / 2 - 2; y++)
        for (let x = 0; x < 100 * w - 2; x++) if (pixel(x, y) !== 255) return `dark at ${x},${y}`
  })
  for (const sign of ["←", "❯", "⏵", "⟵", "✻", "✔", "⇐"]) {
    // Alone in the first cell, with a letter after it: past the soft edge nothing is in the letter's cell, which is blank here.
    await check(`${sign} stays in its cell`, `${sign}\x1b[8mx`, [4, 1], 14, (pixel, { w, h }) => {
      let ink = false
      for (let y = 0; y < h; y++) {
        for (let x = 0; x < w; x++) ink ||= pixel(x, y) > 128
        for (let x = w + 2; x < 2 * w; x++) if (pixel(x, y) > 8) return `ink at ${x},${y}`
      }
      return !ink && "nothing is drawn"
    })
  }
  await browser.close()
}
server.close()
rmSync(site, { recursive: true })
console.log(failed ? `${failed} failed` : "all passed")
process.exit(failed ? 1 : 0)
