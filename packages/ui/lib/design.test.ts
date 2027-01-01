import { expect, test } from "bun:test"
import { readFileSync } from "node:fs"

/** `oklch(L C H / A%)`, as the theme writes it, or `#RRGGBB(AA)`, in 0 to 255. Bun.color reads no oklch. */
function rgba(color: string) {
  if (color.startsWith("#")) return Bun.color(color, "[rgba]")!
  const [L, C, H, alpha = 100] = color.match(/[\d.]+/g)!.map(Number)
  const a = C * Math.cos((H * Math.PI) / 180)
  const b = C * Math.sin((H * Math.PI) / 180)
  const l = (L + 0.3963377774 * a + 0.2158037573 * b) ** 3
  const m = (L - 0.1055613458 * a - 0.0638541728 * b) ** 3
  const s = (L - 0.0894841775 * a - 1.291485548 * b) ** 3
  const linear = [
    4.0767416621 * l - 3.3077115913 * m + 0.2309699292 * s,
    -1.2684380046 * l + 2.6097574011 * m - 0.3413193965 * s,
    -0.0041960863 * l - 0.7034186147 * m + 1.707614701 * s,
  ]
  const srgb = linear.map((x) => (x <= 0.0031308 ? 12.92 * x : 1.055 * x ** (1 / 2.4) - 0.055))
  return [...srgb.map((x) => Math.round(255 * Math.min(1, Math.max(0, x)))), (alpha / 100) * 255]
}

const read = (path: string) => readFileSync(new URL(path, import.meta.url), "utf8")

// The name in DESIGN.md and the theme's variable.
const names = {
  background: "background",
  surface: "surface",
  "on-surface": "foreground",
  "on-surface-muted": "muted-foreground",
  secondary: "secondary",
  border: "border",
  divider: "divider",
  "input-border": "input",
  error: "destructive",
  success: "success",
  warning: "warning",
  "path-direct": "path-direct",
  "path-relay": "path-relay",
  "path-edge": "path-edge",
}

test("DESIGN.md names the colours of the theme", () => {
  const [, light, dark] = read("../styles/globals.css").split(/^(?::root|\.dark),$/m)
  const design = read("../../../DESIGN.md")
  const wrong: string[] = []
  for (const [mode, css] of Object.entries({ light, dark })) {
    const block = design.match(new RegExp(`^  ${mode}:\\n((?:    .*\\n)+)`, "m"))![1]
    for (const [token, variable] of Object.entries(names)) {
      const theme = rgba(css.match(new RegExp(`--${variable}: ([^;]+);`))![1])
      const stated = rgba(block.match(new RegExp(`^    ${token}: "(#\\w+)"`, "m"))![1])
      if (theme.some((part, i) => Math.abs(part - stated[i]) > 2))
        wrong.push(`${mode}.${token}: theme ${theme}, DESIGN.md ${stated}`)
    }
  }
  expect(wrong).toEqual([])
})
