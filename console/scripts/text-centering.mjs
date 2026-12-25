// Where text stands in its box; for check-text-centering.mjs and the admin panel's check-admin.mjs.
export const limit = 0.52 // half a pixel, and the rounding of the capitals' height

/** In the page: every box with one line of text, and how far the middle of its capitals is from the middle of the box (above: negative). */
export function measure() {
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
  const moved = (el) =>
    el &&
    (getComputedStyle(el).transform !== "none" || getComputedStyle(el).translate !== "none" || moved(el.parentElement))
  const shown = (el) =>
    el.checkVisibility({ visibilityProperty: true, opacityProperty: true }) &&
    !el.closest("[hidden],[inert],.xterm,.wterm,.terminal-host")
  const drawn = (style) =>
    parseFloat(style.borderTopWidth) > 0 || !/^(rgba\(0, 0, 0, 0\)|transparent)$/.test(style.backgroundColor)
  const control =
    "button,a[data-slot=button],[role=menuitem],[role=option],[data-slot=badge],[data-slot=kbd],kbd,[data-slot$=trigger]"
  const kindOf = (box, el) =>
    box.closest("[data-slot]") === box
      ? box.dataset.slot
      : (box.getAttribute("role") ?? (box === el && drawn(getComputedStyle(box)) ? "chip" : box.tagName.toLowerCase()))
  const found = []
  const add = (el, box, style, baseline, text) => {
    const rect = box.getBoundingClientRect()
    const at = moved(box) ? (y) => y : snap
    const off = at(baseline) - metrics(style).cap / 2 - (at(rect.top) + at(rect.bottom)) / 2
    const family = /mono/i.test(style.fontFamily.split(",")[0]) ? "mono" : "sans"
    box.dataset.centering ??= String((window.__centeringId = (window.__centeringId ?? 0) + 1))
    found.push({
      id: box.dataset.centering,
      kind: kindOf(box, el),
      family,
      size: parseFloat(style.fontSize),
      height: Math.round(rect.height * 10) / 10,
      off: Math.round(off * 100) / 100,
      text: text.trim().slice(0, 40),
    })
  }
  for (const input of document.querySelectorAll(
    "input:not([type=checkbox],[type=radio],[type=file],[type=hidden],[type=range])",
  )) {
    if (!shown(input) || input.getBoundingClientRect().height < 12) continue
    const style = getComputedStyle(input)
    // A field that is only a line under its text is no box.
    if (!drawn(style)) continue
    // Its text cannot be reached: a copy beside a mark on the same baseline says where the browser puts it.
    const row = document.createElement("div")
    row.style.cssText = "position:fixed;left:0;top:0;visibility:hidden;white-space:nowrap"
    row.innerHTML = '<input value="H"><i style="display:inline-block;width:0;height:0"></i>'
    const copy = row.firstChild
    for (const name of [
      "font-family",
      "font-size",
      "font-weight",
      "font-style",
      "line-height",
      "box-sizing",
      "height",
      "border-width",
      "border-style",
      "padding",
    ])
      copy.style.setProperty(name, style.getPropertyValue(name), "important")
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
    while (
      box &&
      box !== document.body &&
      !box.matches(control) &&
      !(drawn(getComputedStyle(box)) && box.getBoundingClientRect().height <= 44)
    )
      box = box.parentElement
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

/** In the page: every button, toggle group, field and select that is not 32 px high or whose words take two lines. */
export function controls() {
  const shown = (el) =>
    el.checkVisibility({ visibilityProperty: true, opacityProperty: true }) &&
    !el.closest("[hidden],[inert],.xterm,.wterm,.terminal-host")
  const found = []
  for (const el of document.querySelectorAll(
    '.group\\/button, .group\\/toggle, [data-slot="toggle-group"], [data-slot="input-group"], input:not([type=checkbox],[type=radio],[type=file],[type=hidden],[type=range]), select',
  )) {
    // Inside a field (its clear button) or a toggle group (whose outer height counts); a link in a sentence is no box.
    if (
      !shown(el) ||
      el.parentElement.closest('[data-slot="input-group"], [data-slot="toggle-group"]') ||
      el.matches(".hover\\:underline, [data-text-button]")
    )
      continue
    // An input without a box of its own sits in one: a chips field, or text edited where it stands.
    if (el.matches("input") && getComputedStyle(el).borderTopWidth === "0px") continue
    const rect = el.getBoundingClientRect()
    if (rect.width <= 1) continue // for screen readers only
    const range = document.createRange()
    const tops = []
    const walker = document.createTreeWalker(el, NodeFilter.SHOW_TEXT)
    for (let node = walker.nextNode(); node; node = walker.nextNode()) {
      if (!node.data.trim() || !node.parentElement.checkVisibility()) continue
      range.selectNodeContents(node)
      for (const line of range.getClientRects()) if (line.width > 1) tops.push(line.top + line.height / 2)
    }
    const wraps =
      el.matches(".group\\/button, .group\\/toggle") && tops.length > 1 && Math.max(...tops) - Math.min(...tops) > 8
    if (Math.abs(rect.height - 32) > 0.5 || wraps)
      found.push(
        `${el.dataset.slot ?? el.tagName.toLowerCase()} ${Math.round(rect.height * 10) / 10}px${wraps ? " wraps" : ""} "${(el.getAttribute("aria-label") ?? el.innerText ?? el.placeholder ?? "").trim().replace(/\s+/g, " ").slice(0, 40)}"`,
      )
  }
  return found
}
