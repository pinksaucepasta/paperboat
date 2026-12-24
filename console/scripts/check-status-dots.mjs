// Status dots sit on the middle of the letters they are beside, in the rendered picture: rows snap to whole pixels, so
// styles alone do not say where a dot ends up. Each dot's neighbour is replaced by "x" (lowercase names) or "H" (words
// that start with a capital) and the ink of both is compared, at one, two and three pixels per CSS pixel. A list with
// names of both kinds is held to the line half way. Against scripts/pages-stub.mjs (see its header).
//   ORIGIN=http://127.0.0.1:3171 PW_CHROMIUM=<chromium> [PW_MODULE=<playwright-core index.mjs>] [OUT=<dir for pictures>] \
//     node scripts/check-status-dots.mjs
import { mkdirSync } from "node:fs"
const { chromium } = await import(process.env.PW_MODULE ?? "playwright-core")
const origin = process.env.ORIGIN ?? "http://127.0.0.1:3171"
const out = process.env.OUT
if (out) mkdirSync(out, { recursive: true })
const tolerance = 0.5 // CSS pixels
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
  window.dots = [...document.querySelectorAll("span.size-2.rounded-full")]
    .filter(
      (dot) =>
        dot.checkVisibility({ visibilityProperty: true }) &&
        dot.getBoundingClientRect().width === 8 &&
        !dot.closest("[inert]") &&
        inSight(dot),
    )
    .flatMap((dot) => {
      const box = dot.getBoundingClientRect()
      let row = dot.parentElement
      while (row && !row.textContent.trim()) row = row.parentElement
      const walker = document.createTreeWalker(row, NodeFilter.SHOW_TEXT)
      const texts = []
      for (let node = walker.nextNode(); node; node = walker.nextNode()) {
        if (!node.data.trim() || node.parentElement.closest(".sr-only")) continue
        const range = document.createRange()
        range.selectNodeContents(node)
        const at = range.getClientRects()[0]
        if (at) texts.push({ node, gap: Math.min(Math.abs(at.left - box.right), Math.abs(box.left - at.right)) })
      }
      const nearest = texts.sort((a, b) => a.gap - b.gap)[0]
      return nearest ? [{ dot, node: nearest.node, text: nearest.node.data }] : []
    })
  return window.dots.map(({ dot, text }) => ({
    text,
    letters: dot.classList.contains("dot-mixed-letters") ? "mixed" : /^[a-z]/.test(text.trim()) ? "small" : "capital",
  }))
}
/** Puts one letter beside a dot and says where to look. */
const place = ({ index, letter }) => {
  const { dot, node, text } = window.dots[index]
  node.data = letter ?? text
  dot.scrollIntoView({ block: "center" })
  const range = document.createRange()
  range.selectNodeContents(node)
  const box = ({ left, top, right, bottom }) => ({ left, top, right, bottom })
  const rect = range.getClientRects()[0]
  // The page redraws as it polls: a name it replaced has no place any more.
  return rect ? { dot: box(dot.getBoundingClientRect()), text: box(rect) } : null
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
  ["config", "/config"],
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
  for (const [name, path, open] of places) {
    await page.goto(origin + path)
    await page.waitForLoadState("networkidle").catch(() => {})
    await open?.(page)
    await page.waitForTimeout(700)
    const dots = await page.evaluate(findDots)
    const seen = new Set()
    let bad = 0
    const lines = []
    for (const [index, { text, letters }] of dots.entries()) {
      if (seen.has(letters + text) || seen.size > 5) continue
      seen.add(letters + text)
      const off = {}
      let gone = false
      for (const letter of letters === "mixed" ? ["x", "H"] : [letters === "small" ? "x" : "H"]) {
        let at = await page.evaluate(place, { index, letter })
        if (!at) {
          await page.evaluate(findDots)
          at = await page.evaluate(place, { index, letter })
        }
        if ((gone = !at)) break
        const top = Math.floor(Math.min(at.dot.top, at.text.top)) - 1
        const height = Math.ceil(Math.max(at.dot.bottom, at.text.bottom)) + 1 - top
        const middle = async ({ left, right }) => {
          const clip = { x: Math.floor(left) - 1, y: top, width: Math.ceil(right) - Math.floor(left) + 2, height }
          return (await reader.evaluate(inkMiddle, (await page.screenshot({ clip })).toString("base64"))) / scale
        }
        off[letter] = (await middle(at.dot)) - (await middle(at.text))
      }
      const at = gone ? null : await page.evaluate(place, { index })
      if (!at) {
        bad++
        lines.push(`${text.trim().slice(0, 24)} (${letters}) its name could not be measured`)
        continue
      }
      const by = letters === "mixed" ? (off.x + off.H) / 2 : (off.x ?? off.H)
      if (!(Math.abs(by) <= tolerance)) bad++
      lines.push(
        `${text.trim().slice(0, 24)} (${letters}) ${Object.values(off)
          .map((px) => px.toFixed(2))
          .join(" / ")}`,
      )
      if (out && seen.size <= 3) {
        const x = Math.max(0, Math.min(at.dot.left, at.text.left) - 6)
        await page.screenshot({
          path: `${out}/dot-${name}-${seen.size}-${scale}x.png`,
          clip: {
            x,
            y: Math.min(at.dot.top, at.text.top) - 6,
            width: Math.min(260, Math.max(at.dot.right, at.text.right) - x + 6),
            height: 34,
          },
        })
      }
    }
    if (bad || !lines.length) failed++
    console.log(
      `${bad || !lines.length ? "FAIL" : "PASS"}  ${scale}x ${name}: dot below the letter's middle, CSS px: ${lines.join("; ") || "no dots found"}`,
    )
  }
  await context.close()
}
await Promise.all([1, 2, 3].map(run))
await browser.close()
process.exit(failed ? 1 : 0)
