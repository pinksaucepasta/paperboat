// Text sits in the middle of its box: for every field, button, select, badge, tab, key and chip on every page, dialog and menu,
// the middle of the capitals and digits against the middle of the box, in both fonts. Against scripts/pages-stub.mjs (its header
// says how to start the stub and the console).
//   ORIGIN=http://127.0.0.1:3171 PW_CHROMIUM=<chromium> [PW_MODULE=<playwright-core index.mjs>] [OUT=<file for the list, JSON>] \
//     [ONLY=<regex of paths>] [SCREENS=desktop,desktop2x,phone] node scripts/check-text-centering.mjs
// The line is read from the browser's own layout and the capitals from the font; one box of each kind is also read from its
// pixels, so a wrong calculation fails too. Off by half a pixel or more fails.
import { writeFileSync } from "node:fs"
const { chromium } = await import(process.env.PW_MODULE ?? "playwright-core")
const origin = process.env.ORIGIN ?? "http://127.0.0.1:3171"
const limit = 0.5

const screens = {
  desktop: { viewport: { width: 1440, height: 900 }, deviceScaleFactor: 1 },
  desktop2x: { viewport: { width: 1440, height: 900 }, deviceScaleFactor: 2 },
  phone: { viewport: { width: 390, height: 844 }, deviceScaleFactor: 3, hasTouch: true, isMobile: true },
}
const paths = [
  "/", "/?tab=services", "/tunnels", "/tunnels/tunnel_t1", "/network/domains", "/network/regions", "/files", "/files?machine=m1",
  "/terminals", "/environment", "/environment/vaults", "/environment/settings", "/config", "/team", "/billing", "/usage", "/logs",
  "/account", "/account/delete", "/access", "/access?tab=tokens", "/access?tab=test", "/access/tokens/new", "/recipes", "/recipes/new",
  "/settings/agents", "/machines/m1", "/machines/m1/tunnels", "/machines/m1/environment", "/machines/m1/logs", "/cli/authorize",
].filter((path) => !process.env.ONLY || new RegExp(process.env.ONLY).test(path))

/** In the page: every box with one line of text, and how far the middle of its capitals is from the middle of the box (above: negative). */
function measure() {
  const cache = (window.__centering ??= new Map())
  const pen = document.createElement("canvas").getContext("2d")
  const fontOf = (style) => `${style.fontStyle} ${style.fontWeight} ${style.fontSize} ${style.fontFamily}`
  // How far the baseline is below the top of the text, and how high the capitals are.
  const metrics = (style) => {
    const key = `${fontOf(style)} ${style.lineHeight}`
    if (cache.has(key)) return cache.get(key)
    const line = document.createElement("div")
    line.style.cssText = `position:fixed;left:0;top:0;visibility:hidden;white-space:nowrap;font:${fontOf(style)};line-height:${style.lineHeight}`
    line.innerHTML = 'H<i style="display:inline-block;width:0;height:0"></i>'
    document.body.append(line)
    const range = document.createRange()
    range.selectNodeContents(line.firstChild)
    const baseline = line.lastChild.getBoundingClientRect().bottom
    pen.font = `${style.fontWeight} 400px ${style.fontFamily}`
    const found = {
      text: baseline - range.getBoundingClientRect().top,
      cap: (pen.measureText("H").actualBoundingBoxAscent / 400) * parseFloat(style.fontSize),
    }
    line.remove()
    cache.set(key, found)
    return found
  }
  const snap = (y) => Math.round(y * devicePixelRatio) / devicePixelRatio
  // A dialog centred by a transform may stand on half a pixel: box and text move together, neither is rounded alone.
  const moved = (el) => el && (getComputedStyle(el).transform !== "none" || getComputedStyle(el).translate !== "none" || moved(el.parentElement))
  const shown = (el) => el.checkVisibility({ visibilityProperty: true, opacityProperty: true }) && !el.closest("[hidden],[inert],.xterm,.wterm,.terminal-host")
  const drawn = (style) => parseFloat(style.borderTopWidth) > 0 || !/^(rgba\(0, 0, 0, 0\)|transparent)$/.test(style.backgroundColor)
  const control = "button,a[data-slot=button],[role=menuitem],[role=option],[data-slot=badge],[data-slot=kbd],kbd,[data-slot$=trigger]"
  const kindOf = (box, el) => box.closest("[data-slot]") === box ? box.dataset.slot : (box.getAttribute("role") ?? (box === el && drawn(getComputedStyle(box)) ? "chip" : box.tagName.toLowerCase()))
  const found = []
  const add = (el, box, style, baseline, text) => {
    const rect = box.getBoundingClientRect()
    const at = moved(box) ? (y) => y : snap
    const off = at(baseline) - metrics(style).cap / 2 - (at(rect.top) + at(rect.bottom)) / 2
    const family = /mono/i.test(style.fontFamily.split(",")[0]) ? "mono" : "sans"
    box.dataset.centering ??= String((window.__centeringId = (window.__centeringId ?? 0) + 1))
    found.push({ id: box.dataset.centering, kind: kindOf(box, el), family, size: parseFloat(style.fontSize), height: Math.round(rect.height * 10) / 10, off: Math.round(off * 100) / 100, text: text.trim().slice(0, 40) })
  }
  for (const input of document.querySelectorAll("input:not([type=checkbox],[type=radio],[type=file],[type=hidden],[type=range])")) {
    if (!shown(input) || input.getBoundingClientRect().height < 12) continue
    const style = getComputedStyle(input)
    // Its text cannot be reached: a copy beside a mark on the same baseline says where the browser puts it.
    const row = document.createElement("div")
    row.style.cssText = "position:fixed;left:0;top:0;visibility:hidden;white-space:nowrap"
    row.innerHTML = '<input value="H"><i style="display:inline-block;width:0;height:0"></i>'
    const copy = row.firstChild
    for (const name of ["font-family", "font-size", "font-weight", "font-style", "line-height", "box-sizing", "height", "border-width", "border-style", "padding"]) copy.style.setProperty(name, style.getPropertyValue(name), "important")
    document.body.append(row)
    const baseline = row.lastChild.getBoundingClientRect().bottom - copy.getBoundingClientRect().top
    row.remove()
    add(input, input, style, input.getBoundingClientRect().top + baseline, input.value || input.placeholder || "")
  }
  const walker = document.createTreeWalker(document.body, NodeFilter.SHOW_TEXT)
  const range = document.createRange()
  const lines = new Map()
  for (let node = walker.nextNode(); node; node = walker.nextNode()) {
    const el = node.parentElement
    if (!node.data.trim() || !el || /^(SCRIPT|STYLE|TEXTAREA|OPTION)$/.test(el.tagName) || !shown(el)) continue
    range.selectNodeContents(node)
    const rects = range.getClientRects()
    if (!rects.length || el.getBoundingClientRect().width <= 1) continue // for screen readers only
    let box = el
    while (box && box !== document.body && !box.matches(control) && !(drawn(getComputedStyle(box)) && box.getBoundingClientRect().height <= 44)) box = box.parentElement
    if (!box || box === document.body) continue
    const height = box.getBoundingClientRect().height
    if (height > 44 || height < 12) continue
    // An underlined tab leaves room for its line on purpose.
    const { paddingTop, paddingBottom } = getComputedStyle(box)
    if (Math.abs(parseFloat(paddingTop) - parseFloat(paddingBottom)) > 4) continue
    if (!lines.has(box)) lines.set(box, [])
    lines.get(box).push({ el, rect: rects[0], many: rects.length > 1, text: node.data })
  }
  for (const [box, parts] of lines) {
    // One line only: a box with two lines of text has no single middle.
    const tops = parts.map(({ rect }) => rect.top + rect.height / 2)
    if (parts.some(({ many }) => many) || Math.max(...tops) - Math.min(...tops) > 6) continue
    for (const { el, rect, text } of parts) {
      if (!/[A-Z0-9]/.test(text) || /^[^\p{Script=Latin}\d]*$/u.test(text)) continue
      const style = getComputedStyle(el)
      add(el, box, style, rect.top + metrics(style).text, text)
    }
  }
  return found
}

/** The same distance read from a picture: the box's text becomes "HHH", and its rows of ink are compared with the box. */
async function pixels(page, id, scale) {
  const box = page.locator(`[data-centering="${id}"]`).first()
  const clip = await box.evaluate((el, text) => {
    if (!document.querySelector("#centering-plain")) document.head.insertAdjacentHTML("beforeend", "<style id=centering-plain>*::before,*::after{content:none!important}</style>") // rings and lines drawn over the box
    const input = el.matches("input")
    if (input) el.type = "text" // a password shows dots
    if (input) Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value").set.call(el, text)
    else {
      const walker = document.createTreeWalker(el, NodeFilter.SHOW_TEXT)
      for (let node = walker.nextNode(); node; node = walker.nextNode()) if (/[A-Z0-9]/.test(node.data)) node.data = text
    }
    el.style.cssText += ";transition:none;caret-color:transparent;color:#000;background:#fff;border-color:#fff;border-radius:0;box-shadow:none;outline:none"
    for (const other of el.querySelectorAll("*")) other.style.cssText += other.closest("svg,img") ? ";visibility:hidden" : ";transition:none;color:#000;background:none"
    const { x, y, width, height } = el.getBoundingClientRect()
    return { x, y, width, height }
  }, "HHH")
  const top = Math.round(clip.y * scale)
  const bottom = Math.round((clip.y + clip.height) * scale)
  const png = await page.screenshot({ caret: "initial", clip: { x: clip.x, y: top / scale, width: clip.width, height: (bottom - top) / scale } })
  return page.evaluate(async ([data, ratio]) => {
    const image = await createImageBitmap(new Blob([Uint8Array.from(atob(data), (char) => char.charCodeAt(0))])) // not fetch: the page's policy refuses it
    const canvas = new OffscreenCanvas(image.width, image.height).getContext("2d")
    canvas.drawImage(image, 0, 0)
    const { data: bytes } = canvas.getImageData(0, 0, image.width, image.height)
    // Ink per row, so a half covered row counts half.
    const rows = Array.from({ length: image.height }, (_, y) => {
      let most = 0
      for (let x = 0; x < image.width; x++) most = Math.max(most, 255 - bytes[(y * image.width + x) * 4])
      return most / 255
    })
    const full = Math.max(...rows)
    const inked = rows.map((row, y) => [y, row / full]).filter(([, row]) => row > 0.05)
    if (full < 0.3 || !inked.length) return null
    const from = inked[0][0] + 1 - inked[0][1]
    const to = inked.at(-1)[0] + inked.at(-1)[1]
    return ((from + to) / 2 - image.height / 2) / ratio
  }, [png.toString("base64"), scale])
}

const opens = /^(New|Create|Add|Connect|Set up|Edit|Rename|Invite|Share|Filter|Send|Publish|Scan|Change|Upgrade|Rotate|Delete|Remove|Revoke|Actions|Choose|Test|Search|Import|Switch|Protocol|Machine|More)/
const triggers = "button:not([disabled],[role=tab],[type=submit]),[aria-haspopup]:not([disabled])"

const browser = await chromium.launch({ executablePath: process.env.PW_CHROMIUM, args: ["--font-render-hinting=none"] })
const all = []
let wrong = 0

async function screen(name) {
  const context = await browser.newContext(screens[name])
  context.setDefaultTimeout(5_000)
  await context.addCookies(Object.entries({ "pb-dev-session": "rows", "pb-workspace": "personal" }).map(([key, value]) => ({ name: key, value, url: origin })))
  const kinds = new Map()
  const opened = new Set()
  const take = async (page, where) => {
    const rows = await page.evaluate(measure)
    for (const row of rows) {
      const kind = `${row.kind} ${row.family} ${row.size}px in ${row.height}px`
      all.push({ screen: name, where, component: kind, ...row })
      if (!kinds.has(kind)) kinds.set(kind, row)
    }
    return rows
  }
  /** Clicks what opens a dialog, a menu or a list, once per label over all pages, and measures that; then once more inside a dialog. */
  const open = async (page, path, scope, depth) => {
    const labels = await scope.locator(triggers).evaluateAll((all) => all.map((el, index) => [index, (el.getAttribute("aria-label") ?? el.innerText).trim().replace(/\s+/g, " "), el.checkVisibility({ visibilityProperty: true }), el.hasAttribute("aria-haspopup")]))
    for (const [index, label, visible, popup] of labels) {
      const once = `${depth ? path : ""}${label.replace(/\b(of|for|on|to) .*/, "").replace(/\d+/g, "")}`
      if (!visible || !(popup || opens.test(label)) || opened.has(once)) continue
      opened.add(once)
      try {
        await scope.locator(triggers).nth(index).click({ timeout: 1_500 })
        await page.waitForTimeout(350)
        const where = `${path} > ${label.slice(0, 40)}`
        await take(page, where)
        const dialog = page.locator("[role=dialog]:visible").last()
        if (!depth && (await dialog.count())) await open(page, where, dialog, 1)
      } catch {} // covered or gone: another page has the same control
      await page.keyboard.press("Escape")
      await page.waitForTimeout(200)
      if (!depth && new URL(page.url()).pathname !== path.split("?")[0]) await visit(page, path)
    }
  }
  const visit = async (page, path) => {
    await page.goto(origin + path, { waitUntil: "domcontentloaded", timeout: 60_000 })
    await page.evaluate(() => document.fonts.ready)
    await page.waitForTimeout(1_200)
  }
  const queue = [...paths]
  await Promise.all(
    [1, 2].map(async () => {
      const page = await context.newPage()
      for (let path = queue.shift(); path; path = queue.shift()) {
        await visit(page, path)
        await take(page, path)
        await open(page, path, page.locator("body"), 0)
        // One of each new kind from its pixels, on the page as it is now.
        const rows = await page.evaluate(measure)
        for (const row of rows) {
          const kind = `${row.kind} ${row.family} ${row.size}px in ${row.height}px`
          if (kinds.get(kind)?.pixels !== undefined || kinds.get(kind)?.asked) continue
          kinds.set(kind, { ...row, asked: true })
          const real = await pixels(page, row.id, screens[name].deviceScaleFactor).catch(() => null)
          if (real === null) continue
          const agrees = Math.abs(real - row.off) <= 0.3
          kinds.set(kind, { ...row, asked: true, pixels: real })
          if (!agrees) {
            wrong++
            console.log(`FAIL  ${name}: ${kind} is ${real.toFixed(2)} px off in the picture, ${row.off} by calculation  (${path}: ${row.text})`)
          }
        }
      }
    }),
  )
  await context.close()
  const compared = [...kinds.values()].filter((row) => row.pixels !== undefined).length
  console.log(`      ${name}: ${kinds.size} kinds of box, ${compared} also read from pixels`)
}

for (const name of (process.env.SCREENS ?? Object.keys(screens).join()).split(",")) await screen(name)
await browser.close()

// The same box in the same place counts once, however often it was seen.
const places = [...new Map(all.map((row) => [`${row.screen} ${row.where} ${row.component} ${row.text}`, row])).values()]
const off = places.filter((row) => Math.abs(row.off) >= limit)
if (process.env.OUT) writeFileSync(process.env.OUT, JSON.stringify(places))
for (const name of new Set(places.map((row) => row.screen))) {
  const here = places.filter((row) => row.screen === name)
  const bad = off.filter((row) => row.screen === name)
  const by = Object.entries(Object.groupBy(bad, (row) => row.component)).sort((a, b) => b[1].length - a[1].length)
  console.log(`${bad.length ? "FAIL" : "PASS"}  ${name}: ${bad.length} of ${here.length} texts are ${limit} px or more off the middle, in ${by.length} kinds of box`)
  for (const [component, rows] of by) console.log(`      ${String(rows.length).padStart(4)} × ${component}: ${Math.min(...rows.map((row) => row.off))} to ${Math.max(...rows.map((row) => row.off))} px  (${rows[0].where}: ${rows[0].text})`)
}
process.exit(off.length || wrong || !places.length ? 1 : 0)
