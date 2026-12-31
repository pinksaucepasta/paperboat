// Status dots sit on the middle of the letters they are beside, one distance from them, in the rendered picture: rows
// snap to whole pixels, so styles alone do not say where a dot ends up. Each dot's neighbour is replaced by "x" (names
// that are only ever lowercase) or "H" (names written freely, with capitals) and the ink of both is compared, at the
// text's own size and at 13, 15 and 20 px, at one, two and three pixels per CSS pixel.
// Against scripts/pages-stub.mjs (see its header).
//   ORIGIN=http://127.0.0.1:3171 PW_CHROMIUM=<chromium> [PW_MODULE=<playwright-core index.mjs>] [OUT=<dir for pictures>] \
//     node scripts/check-status-dots.mjs
import { mkdirSync } from "node:fs"
import { stubMachines } from "./machine-stub.mjs"
import { terminalDetails } from "./pages-stub.mjs"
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
  // The page redraws as it polls: a name or a dot it replaced has no place any more.
  if (!rect || !dot.isConnected) return null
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

/** The machines have said what runs in their terminals: until then a row has the terminal's own name and another dot. */
const saysNeedsYou = (page) => page.getByText("Needs you").filter({ visible: true }).first().waitFor()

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
    async (page) => {
      await saysNeedsYou(page)
      await page.getByRole("button", { name: "New terminal" }).filter({ visible: true }).first().click()
    },
  ],
  // What a terminal's program says about its work: every state, a name that is cut, and a machine that is away.
  ["terminal-states", "/terminals", saysNeedsYou, undefined, 9],
  [
    "terminal-tabs",
    "/terminals/term_5",
    async (page) => page.getByRole("tab", { name: "Needs you" }).first().waitFor(),
    undefined,
    9,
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
  await stubMachines(context, { terminals: terminalDetails })
  await context.addInitScript(
    (ids) =>
      localStorage.setItem(
        "pb-terminal-layout:acc_0:personal",
        JSON.stringify({ tabs: ids.map((pane) => ({ tree: { pane }, pane })), active: 0 }),
      ),
    ["term_1", "term_5", "term_6", "term_7", "term_8", "term_9"],
  )
  const reader = await context.newPage()
  const page = await context.newPage()
  // The pages poll: what they have stays while it is measured.
  for (const [name, path, open, stub, most = 4] of places) {
    await context.clearCookies({ name: "pb-stub" })
    if (stub) await context.addCookies([{ name: "pb-stub", value: stub, url: origin }])
    await page.goto(origin + path)
    await page.waitForLoadState("networkidle").catch(() => {})
    await open?.(page)
    // The page stays unseen until all of it is there.
    await page
      .locator(".dot-small-letters, .dot-capital-letters")
      .filter({ visible: true })
      .first()
      .waitFor()
      .catch(() => {})
    // The ink of a row's second line, right below its name, is not the name's.
    await page.addStyleTag({ content: "td :has(> * > .dot-capital-letters) + * { visibility: hidden }" })
    await page.waitForTimeout(700)
    const dots = await page.evaluate(findDots)
    const seen = new Set()
    let bad = 0
    const lines = []
    for (const [index, { text, letter }] of dots.entries()) {
      if (seen.has(letter + text) || seen.size >= most) continue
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

/** Every row of the terminal list: the dot right behind the name, the word beside it, all rows of one height, nothing under the menu. */
const rowsWrong = () => {
  const wrong = []
  const rows = [...document.querySelectorAll("tr")].filter((row) => row.querySelector(".dot-capital-letters"))
  const box = (element) => element.getBoundingClientRect()
  let words = 0
  for (const row of rows) {
    const mark = row.querySelector(".dot-capital-letters")
    const [name, line] = [mark.previousElementSibling, mark.parentElement.parentElement]
    const word = mark.parentElement.nextElementSibling
    const under = line.nextElementSibling
    const menu = row.querySelector('button[aria-label^="Actions for"]')
    const say = (what) => wrong.push(`${name.textContent.slice(0, 20)}: ${what}`)
    if (Math.abs(box(mark).left - box(name).right - 8) > 1) say(`dot ${box(mark).left - box(name).right} from the name`)
    if (box(name).width < 24) say("no room for the name")
    if (word) {
      words++
      const gap = box(word).left - box(mark).right
      if (gap < 4 || gap > 8) say(`word ${gap} from the dot`)
      if (Math.abs(box(word).bottom - box(name).bottom) > 1) say("word not on the name's line")
    }
    if (under && box(under).top < box(name).bottom) say("second line runs into the name")
    const middle = (one) => (box(one).top + box(one).bottom) / 2
    if (!under && Math.abs(middle(name) - middle(row)) > 1.5) say(`${middle(name) - middle(row)} from the row's middle`)
    if (menu && Math.max(box(word ?? mark).right, under ? box(under).right : 0) > box(menu).left)
      say("runs under the menu")
    if (Math.abs(box(row).height - box(rows[0]).height) > 1)
      say(`row ${box(row).height} high, others ${box(rows[0]).height}`)
  }
  return words < 5 ? [...wrong, `${words} rows with a word`] : wrong
}
async function runRows(width) {
  const context = await browser.newContext({ viewport: { width, height: 900 }, reducedMotion: "reduce" })
  await context.addCookies(
    Object.entries({ "pb-dev-session": "rows", "pb-workspace": "personal" }).map(([key, value]) => ({
      name: key,
      value,
      url: origin,
    })),
  )
  await stubMachines(context, { terminals: terminalDetails })
  const page = await context.newPage()
  await page.goto(`${origin}/terminals`)
  await page
    .getByText("Needs you")
    .filter({ visible: true })
    .first()
    .waitFor()
    .catch(() => {})
  const wrong = await page.evaluate(rowsWrong)
  if (wrong.length) failed++
  console.log(
    `${wrong.length ? "FAIL" : "PASS"}  ${width} px: every terminal's dot and word behind its name  ${wrong.join("; ")}`,
  )
  await context.close()
}

await Promise.all([...[1, 2, 3].map(run), ...[360, 768, 1280].map(runRows)])
await browser.close()
process.exit(failed ? 1 : 0)
