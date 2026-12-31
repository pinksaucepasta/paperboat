// Status dots sit on the middle of the letters they are beside, one distance from them, in the rendered picture: rows
// snap to whole pixels, so styles alone do not say where a dot ends up. Each dot's neighbour is replaced by "x" (names
// that are only ever lowercase) or "H" (names written freely, with capitals) and the ink of both is compared, at the
// text's own size and at 13, 15 and 20 px, at one, two and three pixels per CSS pixel.
// Against scripts/pages-stub.mjs (see its header).
//   ORIGIN=http://127.0.0.1:3171 PW_CHROMIUM=<chromium> [PW_MODULE=<playwright-core index.mjs>] [OUT=<dir for pictures>] \
//     node scripts/check-status-dots.mjs
import { mkdirSync } from "node:fs"
const { chromium } = await import(process.env.PW_MODULE ?? "playwright-core")
const origin = process.env.ORIGIN ?? "http://127.0.0.1:3171"
const out = process.env.OUT
if (out) mkdirSync(out, { recursive: true })
// CSS pixels. A 1x screen rounds a box and its letters by half a pixel, and glyph hinting a little more.
const tolerance = (scale) => (scale === 1 ? 0.6 : 0.5)
const distance = 8 // CSS pixels between a name and its dot
let failed = 0
const browser = await chromium.launch({ executablePath: process.env.PW_CHROMIUM })

/** Marks the dots on screen and the text nearest to each; returns their names and what they are beside. */
const findDots = () => {
  const layer = (element) =>
    element?.closest('[data-slot$="-content"], [data-slot$="-overlay"], [role="dialog"]') ?? null
  const inSight = (dot) => {
    const { left, top } = dot.getBoundingClientRect()
    return layer(document.elementFromPoint(left + 4, top + 4)) === layer(dot)
  }
  const marks = ".dot-small-letters, .dot-capital-letters"
  window.dots = [...document.querySelectorAll("span.size-2.rounded-full")]
    .filter(
      (dot) =>
        dot.closest(marks) &&
        dot.checkVisibility({ visibilityProperty: true }) &&
        dot.getBoundingClientRect().width === 8 &&
        !dot.closest("[inert]") &&
        inSight(dot),
    )
    .flatMap((dot) => {
      const mark = dot.closest(marks)
      const walker = document.createTreeWalker(mark.parentElement, NodeFilter.SHOW_TEXT)
      for (let node = walker.nextNode(); node; node = walker.nextNode()) {
        if (!node.data.trim() || node.parentElement.closest(".sr-only") || mark.contains(node)) continue
        return [{ dot, mark, node, text: node.data }]
      }
      return []
    })
  return window.dots.map(({ mark, text }) => ({
    text,
    letter: mark.classList.contains("dot-capital-letters") ? "H" : "x",
  }))
}
/** Puts one letter beside a dot, at a size or the page's own, and says where to look. */
const place = ({ index, letter, size }) => {
  const { dot, mark, node, text } = window.dots[index]
  node.data = letter ?? text
  for (const element of [mark.parentElement, node.parentElement]) element.style.fontSize = size ? `${size}px` : ""
  dot.scrollIntoView({ block: "center" })
  const range = document.createRange()
  range.selectNodeContents(node)
  const box = ({ left, top, right, bottom }) => ({ left, top, right, bottom })
  const rect = range.getClientRects()[0]
  // The page redraws as it polls: a name it replaced has no place any more.
  if (!rect) return null
  const at = box(dot.getBoundingClientRect())
  return { dot: at, text: box(rect), gap: at.left >= rect.right ? at.left - rect.right : rect.left - at.right }
}
/** The middle of the ink of a picture, by weight, in its pixels. */
const inkMiddle = async (png) => {
  const image = await createImageBitmap(await (await fetch(`data:image/png;base64,${png}`)).blob())
  const canvas = new OffscreenCanvas(image.width, image.height)
  const context = canvas.getContext("2d")
  context.drawImage(image, 0, 0)
  const { data } = context.getImageData(0, 0, image.width, image.height)
  let sum = 0
  let weight = 0
  for (let y = 0; y < image.height; y++)
    for (let x = 0; x < image.width; x++) {
      const at = (y * image.width + x) * 4
      const ink = Math.abs(data[at] - data[0]) + Math.abs(data[at + 1] - data[1]) + Math.abs(data[at + 2] - data[2])
      if (ink < 24) continue
      sum += ink * (y + 0.5)
      weight += ink
    }
  return weight ? sum / weight : NaN
}

const places = [
  ["machines", "/"],
  ["machine", "/machines/m1"],
  ["tunnels", "/tunnels"],
  ["tunnel", "/tunnels/tunnel_t1"],
  ["temporary-tunnel", "/tunnels/tunnel_p1"],
  ["config", "/config"],
  ["files", "/files"],
  ["regions", "/network/regions", undefined, "selfhost"],
  ["region", "/network/regions/eu", undefined, "selfhost"],
  ["node", "/network/regions/eu", async (page) => page.getByText("Frankfurt 1").first().click(), "selfhost"],
  [
    "terminals",
    "/terminals",
    async (page) => page.getByRole("button", { name: "New terminal" }).filter({ visible: true }).first().click(),
  ],
  [
    "palette",
    "/",
    async (page) => {
      // The shortcut does nothing until the header has hydrated: the key's name (Ctrl K) is rendered only then.
      await page.waitForFunction(
        () =>
          /Mac|iPhone|iPad/.test(navigator.platform) ||
          [...document.querySelectorAll('button[aria-label="Search"] kbd')].some((key) => key.textContent === "Ctrl K"),
      )
      await page.keyboard.press("Control+k")
      await page.getByRole("option", { name: "Open a terminal" }).click()
      await page.getByRole("option", { name: /homelab/ }).waitFor()
    },
  ],
]
async function run(scale) {
  const context = await browser.newContext({
    viewport: { width: 1280, height: 900 },
    deviceScaleFactor: scale,
    reducedMotion: "reduce",
  })
  await context.addCookies(
    Object.entries({ "pb-dev-session": "rows", "pb-workspace": "personal" }).map(([key, value]) => ({
      name: key,
      value,
      url: origin,
    })),
  )
  const reader = await context.newPage()
  const page = await context.newPage()
  // The pages poll: what they have stays while it is measured.
  for (const [name, path, open, stub] of places) {
    await context.clearCookies({ name: "pb-stub" })
    if (stub) await context.addCookies([{ name: "pb-stub", value: stub, url: origin }])
    await page.goto(origin + path)
    await page.waitForLoadState("networkidle").catch(() => {})
    await open?.(page)
    await page.waitForTimeout(700)
    const dots = await page.evaluate(findDots)
    const seen = new Set()
    let bad = 0
    const lines = []
    for (const [index, { text, letter }] of dots.entries()) {
      if (seen.has(letter + text) || seen.size > 3) continue
      seen.add(letter + text)
      const measured = []
      for (const size of [undefined, 13, 15, 20]) {
        let at = await page.evaluate(place, { index, letter, size })
        if (!at) {
          await page.evaluate(findDots)
          at = await page.evaluate(place, { index, letter, size })
        }
        if (!at) {
          bad++
          measured.push("its name could not be measured")
          break
        }
        const middle = async ({ left, right }) => {
          const top = Math.floor(Math.min(at.dot.top, at.text.top)) - 1
          const height = Math.ceil(Math.max(at.dot.bottom, at.text.bottom)) + 1 - top
          const clip = { x: Math.floor(left) - 1, y: top, width: Math.ceil(right) - Math.floor(left) + 2, height }
          return (await reader.evaluate(inkMiddle, (await page.screenshot({ clip })).toString("base64"))) / scale
        }
        let off = (await middle(at.dot)) - (await middle(at.text))
        // A page still arriving can move, or draw the name again, between the reading of the places and the pictures: then
        // both are taken again.
        for (let tries = 0; tries < 5; tries++) {
          const now = await page.evaluate(place, { index, letter, size })
          if (now && now.dot.top === at.dot.top && now.dot.left === at.dot.left) break
          if (!now) await page.evaluate(findDots)
          at = now ?? (await page.evaluate(place, { index, letter, size })) ?? at
          off = (await middle(at.dot)) - (await middle(at.text))
        }
        if (!(Math.abs(off) <= tolerance(scale)) || !(Math.abs(at.gap - distance) <= 1)) bad++
        measured.push(`${size ?? "own"}: ${off.toFixed(2)} at ${at.gap.toFixed(1)}`)
        if (out && !size && seen.size <= 3) {
          await page.evaluate(place, { index })
          const x = Math.max(0, Math.min(at.dot.left, at.text.left) - 6)
          await page.screenshot({
            path: `${out}/dot-${name}-${seen.size}-${scale}x.png`,
            clip: { x, y: Math.min(at.dot.top, at.text.top) - 6, width: 260, height: 40 },
          })
        }
      }
      await page.evaluate(place, { index }).catch(() => {})
      lines.push(`${text.trim().slice(0, 24)} (${letter}) ${measured.join(", ")}`)
    }
    if (bad || !lines.length) failed++
    console.log(
      `${bad || !lines.length ? "FAIL" : "PASS"}  ${scale}x ${name}: dot below the letter's middle and its distance, CSS px: ${lines.join("; ") || "no dots found"}`,
    )
  }
  await context.close()
}
await Promise.all([1, 2, 3].map(run))
await browser.close()
process.exit(failed ? 1 : 0)
