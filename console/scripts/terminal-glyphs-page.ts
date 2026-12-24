// The page scripts/check-terminal-glyphs.mjs opens: the console's own terminal, font and character drawing, without a machine.
import { WTerm } from "@wterm/dom"
import "@wterm/dom/css"
import "../../packages/ui/styles/fonts.css"
import { loadGhosttyCores } from "../lib/terminal/ghostty-core"
import { loadTerminalGlyphs, terminalGlyph } from "../lib/terminal/glyphs"
import { resolveTerminalTheme, terminalThemeColors, terminalThemeStyle } from "../lib/terminal/themes"

const theme = { ...resolveTerminalTheme("paperboat-dark", "dark"), foreground: "#ffffff", background: "#000000" }
const cores = loadGhosttyCores("/ghostty.wasm")
let shown: WTerm | null = null

const page = {
  /** Shows `text` in a new terminal and returns its cell, and where the first one is, in device pixels. */
  async show(text: string, columns: number, rows: number, fontSize: number) {
    shown?.destroy()
    const host = document.createElement("div")
    host.className = "terminal-host"
    document.body.replaceChildren(host)
    for (const [name, value] of Object.entries(terminalThemeStyle(theme))) host.style.setProperty(name, String(value))
    host.style.setProperty("--term-font-size", `${fontSize}px`)
    host.classList.add("wterm")
    await document.fonts.load(`${fontSize}px "Mono Latin"`)
    const core = (await cores)({
      scrollbackLimit: 1000,
      foregroundColor: theme.foreground,
      backgroundColor: theme.background,
    })
    const styleCell = await loadTerminalGlyphs(host)
    shown = new WTerm(host, { core, autoResize: false, cols: columns, rows, cursorBlink: false, styleCell })
    await shown.init()
    shown.setThemeColors(terminalThemeColors(theme))
    shown.write(`\x1b[?25l${text}`)
    await new Promise((resolve) => setTimeout(resolve, 100))
    const grid = host.querySelector(".term-grid")!.getBoundingClientRect()
    const css = (name: string) => parseFloat(host.style.getPropertyValue(name))
    const [x, y, w, h] = [grid.left, grid.top, css("--term-cell-width"), css("--term-row-height")].map((n) =>
      Math.round(n * devicePixelRatio),
    )
    return { x, y, w, h }
  },
  terminalGlyph,
}
export type GlyphsPage = typeof page
Object.assign(window, { page })
