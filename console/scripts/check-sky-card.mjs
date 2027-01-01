// The thank-you card (a server without billing): at every hour and card width the sun, the moon and the boat never meet
// the words, against scripts/pages-stub.mjs (its header says how to start the stub and the console).
//   ORIGIN=http://127.0.0.1:3171 PW_CHROMIUM=<chromium> [PW_MODULE=<playwright-core index.mjs>] [SHOTS=<dir>] \
//     node scripts/check-sky-card.mjs
import { mkdirSync } from "node:fs"
const { chromium } = await import(process.env.PW_MODULE ?? "playwright-core")
const origin = process.env.ORIGIN ?? "http://127.0.0.1:3171"
const shots = process.env.SHOTS
if (shots) mkdirSync(shots, { recursive: true })
const browser = await chromium.launch({ executablePath: process.env.PW_CHROMIUM })
let failed = 0
const fail = (what) => {
  failed++
  console.log(`FAIL  ${what}`)
}

async function open(hour, minute, options) {
  const context = await browser.newContext(options)
  await context.addCookies(
    Object.entries({ "pb-stub": "selfhost", "pb-dev-session": "rows", "pb-workspace": "personal" }).map(
      ([name, value]) => ({ name, value, url: origin }),
    ),
  )
  const page = await context.newPage()
  await page.clock.setFixedTime(new Date(2026, 11, 24, hour, minute))
  await page.goto(origin, { timeout: 90_000 })
  await page
    .locator("[data-paperboat-card]")
    .getByText(/^Version /)
    .waitFor({ timeout: 60_000 })
  return { context, page }
}

/** Every body that is drawn and meets the glyphs of the words, with the boat at 40 places of its trip. */
const meetings = (card) => {
  const words = [...card.querySelectorAll("[data-sky-words] p")].flatMap((p) => {
    const range = document.createRange()
    range.selectNodeContents(p)
    return [...range.getClientRects()].filter((r) => r.width > 0)
  })
  const meets = (element) => {
    const b = element.getBoundingClientRect()
    const style = getComputedStyle(element)
    if (!b.width || style.display === "none" || style.visibility === "hidden" || style.opacity === "0") return false
    return words.some((w) => b.left < w.right && b.right > w.left && b.top < w.bottom && b.bottom > w.top)
  }
  const found = []
  for (const name of ["sun", "moon"]) if (meets(card.querySelector(`[data-sky-${name}]`))) found.push(name)
  const sail = card.querySelector("[data-sky-sail]")
  const trip = sail.getAnimations()[0]
  trip.pause()
  for (let step = 0; step < 40; step++) {
    trip.currentTime = 45_000 * (step / 40)
    if ([...sail.children].some(meets)) {
      found.push(`boat at step ${step}`)
      break
    }
  }
  // The thanks in two lines, three on a narrow card, with the version under them.
  const lines = new Set(words.map((w) => Math.round(w.bottom))).size
  if (lines !== (card.clientWidth < 260 ? 4 : 3)) found.push(`${lines} lines of words`)
  if (words.some((w) => w.right > card.getBoundingClientRect().right - 8)) found.push("words reach the edge")
  return found
}

for (let hour = 0; hour < 24; hour++) {
  const { context, page } = await open(hour, 0, { viewport: { width: 1440, height: 900 } })
  const card = page.locator("[data-paperboat-card]")
  for (const width of [160, 175, 260, 400, 600]) {
    await card.evaluate(
      (element, width) => Object.assign(element.style, { width: `${width}px`, justifySelf: "start" }),
      width,
    )
    const found = await card.evaluate(meetings)
    if (found.length) fail(`${hour}:00 at ${width}px: ${found.join(", ")}`)
  }
  await context.close()
}
console.log(`${failed ? "FAIL" : "PASS"}  24 hours at 5 widths`)

if (shots)
  for (const [name, hour, minute] of [
    ["noon", 12, 0],
    ["ten", 10, 0],
    ["sunset", 18, 0],
    ["night", 23, 0],
  ]) {
    const { context, page } = await open(hour, minute, {
      viewport: { width: 390, height: 844 },
      hasTouch: true,
      isMobile: true,
      deviceScaleFactor: 2,
    })
    await page.screenshot({ path: `${shots}/card-${name}-390.png` })
    await context.close()
  }
await browser.close()
process.exit(failed ? 1 : 0)
