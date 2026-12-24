const { chromium } = await import(process.env.PW_MODULE ?? "playwright-core")
const browser = await chromium.launch({ executablePath: process.env.PW_CHROMIUM })
const only = process.env.ZZ_ONLY?.split(",").filter(Boolean)
const pages = [
  ["recipes", "/?tab=recipes", "personal"],
  ["tunnel", "/tunnels/tunnel_t1", "personal"],
  ["tunnels", "/tunnels", "personal"],
  ["github-callback", "/github/callback", "personal"],
  ["access-history", "/access?tab=history", "acme"],
  ["machine-tunnels", "/machines/m1/tunnels", "personal"],
].filter(([name]) => !only || only.includes(name))
const widths = [390, 1024, 1440]
const work = pages.flatMap(([n, p, s]) => widths.map((width) => [n, p, s, width]))
let next = 0
const waitForPage = async (page, name) => {
  if (name === "recipes") await page.locator("#machines-table tbody td:first-child a").first().waitFor({ timeout: 120000 })
  else if (name === "tunnel") {
    await page.locator("[data-link-header] h1").first().waitFor({ timeout: 120000 })
    await page.locator("[data-link-header] span.size-2.rounded-full").first().waitFor({ timeout: 30000 })
    await page.locator('button[aria-label="Rename"]:not([disabled])').waitFor({ timeout: 30000 }).catch(() => {})
    await page.waitForTimeout(1200)
  } else if (name === "tunnels") {
    await page.locator("tbody tr").filter({ hasText: "staging-api" }).first().waitFor({ timeout: 120000 })
    await page.waitForTimeout(1200)
  } else if (name === "github-callback") {
    await page.getByText("GitHub not connected").waitFor({ timeout: 120000 })
  } else if (name === "access-history") {
    await page.locator("[data-version]").first().waitFor({ timeout: 120000 })
  } else if (name === "machine-tunnels") {
    await page.locator("tbody a[href^='/tunnels/']").first().waitFor({ timeout: 120000 })
  }
  await page.waitForTimeout(700)
}
const r2 = (n) => Number(n.toFixed(2))
const measure = async (page, name, width) => {
  if (name === "recipes") {
    return page.evaluate(() => {
      const table = document.querySelector("#machines-table table")
      const box = (el) => { const r = el.getBoundingClientRect(); return { l: +r.left.toFixed(2), r: +r.right.toFixed(2), t: +r.top.toFixed(2), b: +r.bottom.toFixed(2), w: +r.width.toFixed(2), h: +r.height.toFixed(2) } }
      const textBox = (el) => {
        const w = document.createTreeWalker(el, NodeFilter.SHOW_TEXT)
        const rects = []
        for (let n = w.nextNode(); n; n = w.nextNode()) if (n.data.trim()) {
          const rg = document.createRange(); rg.selectNodeContents(n)
          rects.push(...[...rg.getClientRects()].filter((x) => x.width > 0).map((x) => ({ l: x.left, r: x.right, t: x.top, b: x.bottom })))
        }
        return rects.length ? { l: Math.min(...rects.map(x => x.l)), r: Math.max(...rects.map(x => x.r)), t: Math.min(...rects.map(x => x.t)), b: Math.max(...rects.map(x => x.b)) } : null
      }
      const heads = [...table.querySelectorAll("thead th")]
      const mh = heads.find((x) => x.textContent.trim() === "Machine")
      const rh = heads.find((x) => x.textContent.trim() === "Recipe")
      const mt = mh && textBox(mh), rt = rh && textBox(rh)
      const header = {
        machine: mh && box(mh), recipe: rh && box(rh),
        machineText: mt && { l: +mt.l.toFixed(2), r: +mt.r.toFixed(2), t: +mt.t.toFixed(2), b: +mt.b.toFixed(2) },
        recipeText: rt && { l: +rt.l.toFixed(2), r: +rt.r.toFixed(2), t: +rt.t.toFixed(2), b: +rt.b.toFixed(2) },
        overlap: mt && rt ? Math.max(0, Math.min(mt.r, rt.r) - Math.max(mt.l, rt.l)) : null,
        separated: mt && rt ? mt.r <= rt.l + 0.5 : null,
      }
      const links = [...table.querySelectorAll("tbody td:first-child a")].filter((a) => a.getBoundingClientRect().width > 0)
      const names = links.map((a) => {
        const el = a.firstElementChild ?? a
        const r = el.getBoundingClientRect()
        const td = a.closest("td").getBoundingClientRect()
        return { text: a.textContent.trim(), client: el.clientWidth, scroll: el.scrollWidth, w: +r.width.toFixed(2), cellRight: +td.right.toFixed(2), cut: el.clientWidth < 1 || el.scrollWidth > el.clientWidth + 1 }
      })
      const rows = [...table.querySelectorAll("tbody tr")].filter((tr) => tr.getBoundingClientRect().height > 0)
      const rowInfo = rows.map((tr) => {
        const tds = [...tr.children].filter((td) => td.tagName === "TD" && td.getBoundingClientRect().width > 0)
        const menu = [...tr.querySelectorAll("button")].find((b) => /^Actions for /.test(b.getAttribute("aria-label") || ""))
        const last = tds.at(-1)
        const child = last ? [...last.children].find((x) => x.tagName === "SPAN" && x.className.includes("justify-end")) ?? last.firstElementChild : null
        return {
          text: tr.innerText.replace(/\s+/g, " ").trim().slice(0, 40),
          tds: tds.map((td) => { const r = td.getBoundingClientRect(); return { l: +r.left.toFixed(2), r: +r.right.toFixed(2), w: +r.width.toFixed(2), text: td.innerText.replace(/\s+/g, " ").trim().slice(0, 18) } }),
          menu: menu ? box(menu) : null,
          actionChild: child ? box(child) : null,
          lastCell: last ? box(last) : null,
        }
      })
      const phone = rowInfo.find((x) => x.text.includes("Pixel 9"))
      const machine = rowInfo.find((x) => x.text.startsWith("homelab"))
      const sameTds = phone && machine && phone.tds.length === machine.tds.length && phone.tds.every((td, i) => Math.abs(td.l - machine.tds[i].l) < 0.5 && Math.abs(td.r - machine.tds[i].r) < 0.5)
      const allMenus = rowInfo.map((x) => x.menu).filter(Boolean)
      const menuEdges = allMenus.map((m) => ({ l: m.l, r: m.r }))
      const menuSame = allMenus.length > 1 && allMenus.every((m) => Math.abs(m.l - allMenus[0].l) < 0.5 && Math.abs(m.r - allMenus[0].r) < 0.5)
      return {
        side: document.documentElement.scrollWidth - document.documentElement.clientWidth,
        header,
        cutNames: names.filter((n) => n.cut),
        names: names.map((n) => ({ text: n.text, client: n.client, scroll: n.scroll })),
        phoneTds: phone?.tds, machineTds: machine?.tds, sameTds,
        menuEdges, menuSame,
        phoneMenu: phone?.menu, machineMenu: machine?.menu,
        phoneActionChild: phone?.actionChild, phoneLastCell: phone?.lastCell,
      }
    })
  }
  if (name === "tunnel") {
    // Reveal the hover-only pencil before measuring/screenshotting.
    await page.locator("[data-link-header] h1").first().hover().catch(() => {})
    await page.waitForTimeout(500)
    return page.evaluate(() => {
      const h1 = document.querySelector("[data-link-header] h1")
      const parent = h1.parentElement
      const dot = parent.querySelector("span.size-2.rounded-full")
      const pencil = parent.querySelector('button[aria-label="Rename"]')
      const box = (el) => { const r = el.getBoundingClientRect(); return { l: +r.left.toFixed(2), r: +r.right.toFixed(2), t: +r.top.toFixed(2), b: +r.bottom.toFixed(2), w: +r.width.toFixed(2), h: +r.height.toFixed(2) } }
      const rg = document.createRange(); rg.selectNodeContents(h1)
      const tr = [...rg.getClientRects()].filter((x) => x.width > 0)[0]
      const hb = box(h1), db = dot && box(dot), pb = pencil && box(pencil)
      return {
        name: h1.textContent.trim(), h1: hb, nameTextRight: tr ? +tr.right.toFixed(2) : null,
        dot: db, dotOpacity: dot ? getComputedStyle(dot).opacity : null,
        pencil: pb, pencilOpacity: pencil ? getComputedStyle(pencil).opacity : null,
        pencilDisabled: pencil ? pencil.disabled : null,
        order: db && pb ? hb.l < db.l && db.r <= pb.l + 0.01 : false,
        gapTextToDot: tr && db ? +(db.l - tr.right).toFixed(2) : null,
        gapBoxToDot: db ? +(db.l - hb.r).toFixed(2) : null,
        dotWidth: db?.w, dotHeight: db?.h,
      }
    })
  }
  if (name === "github-callback") {
    return page.evaluate(() => {
      const root = document.querySelector("[data-github-callback]") || document.body
      const box = (el) => { const r = el.getBoundingClientRect(); return { l: +r.left.toFixed(2), r: +r.right.toFixed(2), t: +r.top.toFixed(2), b: +r.bottom.toFixed(2), w: +r.width.toFixed(2), h: +r.height.toFixed(2) } }
      const locate = (needle) => {
        const w = document.createTreeWalker(root, NodeFilter.SHOW_TEXT)
        for (let n = w.nextNode(); n; n = w.nextNode()) {
          const i = n.data.indexOf(needle)
          if (i < 0) continue
          const rg = document.createRange(); rg.setStart(n, i); rg.setEnd(n, i + needle.length)
          const rects = [...rg.getClientRects()].filter((x) => x.width > 0 && x.height > 0).map((x) => ({ l: +x.left.toFixed(2), r: +x.right.toFixed(2), t: +x.top.toFixed(2), b: +x.bottom.toFixed(2) }))
          if (!rects.length) continue
          return { needle, rects, l: Math.min(...rects.map(x => x.l)), r: Math.max(...rects.map(x => x.r)), t: Math.min(...rects.map(x => x.t)), b: Math.max(...rects.map(x => x.b)) }
        }
        return null
      }
      const sentence = locate("send the connection back") || locate("GitHub didn’t")
      const action = locate("Try again from Config sync")
      const code = root.querySelector("[data-error-reference]")
      const refWrap = code?.closest("span")
      const ref = refWrap ? box(refWrap) : null
      const codeText = code?.textContent.trim() ?? null
      const lineOrder = (a, b) => a && b ? (a.t < b.t - 0.5 || (Math.abs(a.t - b.t) <= 0.5 && a.l < b.l - 0.5)) : false
      const beforeRef = action && ref ? (action.b <= ref.t + 1 || (Math.abs(action.t - ref.t) < 1 && action.l < ref.l)) : false
      return {
        outcomeText: root.innerText.replace(/\s+/g, " ").trim().slice(0, 300),
        sentence, action, ref, codeText,
        hasRef: Boolean(code && /^support_/.test(codeText || "")),
        refTruncated: code ? code.scrollWidth > code.clientWidth + 1 : null,
        orderSentenceAction: lineOrder(sentence, action),
        orderActionRef: beforeRef,
        verticalGapActionToRef: action && ref ? +(ref.t - action.b).toFixed(2) : null,
        allOrdered: lineOrder(sentence, action) && beforeRef,
      }
    })
  }
  if (name === "access-history") {
    return page.evaluate(() => {
      const box = (el) => { const r = el.getBoundingClientRect(); return { l: +r.left.toFixed(2), r: +r.right.toFixed(2), t: +r.top.toFixed(2), b: +r.bottom.toFixed(2), w: +r.width.toFixed(2) } }
      const rows = [...document.querySelectorAll("[data-version]")].map((row) => {
        const line = row.firstElementChild
        const spans = [...line.children]
        const about = spans.find((el) => el.tagName === "SPAN" && el.className.includes("flex-[2]")) ?? spans[2]
        const actions = spans.find((el) => el.tagName === "SPAN" && el.className.includes("w-40")) ?? spans.at(-1)
        const time = about?.querySelector("time")
        const display = about ? getComputedStyle(about).display : null
        const ar = about?.getBoundingClientRect(), tr = time?.getBoundingClientRect()
        const actionButtons = [...(actions?.querySelectorAll("button") ?? [])].map((b) => box(b))
        return {
          version: row.getAttribute("data-version"),
          aboutDisplay: display,
          about: ar ? box(about) : null,
          timeText: time?.textContent.trim() ?? null,
          time: tr && tr.width > 0 ? box(time) : null,
          aboutText: about?.innerText.replace(/\s+/g, " ").trim().slice(0, 80) ?? null,
          actions: actions ? box(actions) : null,
          actionButtons,
        }
      })
      const visible = rows.filter((r) => r.about && r.about.w > 0 && r.aboutDisplay !== "none")
      const lefts = visible.map((r) => r.about.l)
      const timeLefts = visible.map((r) => r.time?.l).filter((x) => x != null)
      const same = visible.length > 0 && lefts.every((x) => Math.abs(x - lefts[0]) < 0.5) && timeLefts.every((x) => Math.abs(x - timeLefts[0]) < 0.5)
      return { rows, visibleColumns: visible.length, aboutLefts: lefts, timeLefts, same }
    })
  }
  if (name === "tunnels" || name === "machine-tunnels") {
    return page.evaluate(() => {
      const box = (el) => { const r = el.getBoundingClientRect(); return { l: +r.left.toFixed(2), r: +r.right.toFixed(2), t: +r.top.toFixed(2), b: +r.bottom.toFixed(2), w: +r.width.toFixed(2), h: +r.height.toFixed(2) } }
      const table = document.querySelector("table")
      if (!table) return { error: "no table" }
      const heads = [...table.querySelectorAll("thead th")]
      const statusIdx = heads.findIndex((th) => th.textContent.trim() === "Status")
      const rows = [...table.querySelectorAll("tbody tr")].filter((tr) => tr.getBoundingClientRect().height > 0).map((tr) => {
        const cells = [...tr.children]
        const first = cells[0]?.innerText.replace(/\s+/g, " ").trim()
        const sc = statusIdx >= 0 ? cells[statusIdx] : null
        const span = sc?.querySelector("span.truncate")
        const spilled = span?.closest("span.flex") ?? span
        const sr = sc?.getBoundingClientRect(), r = span?.getBoundingClientRect()
        return {
          first,
          statusVisible: Boolean(sr && sr.width > 0 && sc.checkVisibility?.({ visibilityProperty: true })),
          statusCell: sr && sr.width > 0 ? box(sc) : null,
          statusText: sc?.innerText.replace(/\s+/g, " ").trim() ?? null,
          spanText: span?.textContent.trim() ?? null,
          spanTitle: span?.getAttribute("title") ?? null,
          spanBox: r && r.width > 0 ? box(span) : null,
          spanClient: span?.clientWidth ?? null,
          spanScroll: span?.scrollWidth ?? null,
          cut: span && r && r.width > 0 ? span.scrollWidth > span.clientWidth + 1 : null,
          cellHTML: sc?.innerHTML ?? null,
          allCellText: cells.map((c) => c.innerText.replace(/\s+/g, " ").trim()).filter(Boolean),
        }
      })
      const problem = rows.filter((r) => r.first?.includes("staging-api") || (/Can’t reach|App not responding|Machine disconnected|Region is down|Checking the node/.test(r.statusText || "")))
      return { side: document.documentElement.scrollWidth - document.documentElement.clientWidth, statusIdx, tables: document.querySelectorAll("table").length, t3links: document.querySelectorAll('tbody a[href="/tunnels/tunnel_t3"]').length, rows, problem }
    })
  }
  return null
}
await Promise.all(Array.from({ length: 4 }, async () => {
  while (next < work.length) {
    const [name, path, space, width] = work[next++]
    const context = await browser.newContext({ viewport: { width, height: width < 500 ? 844 : 900 }, ...(width < 500 && { hasTouch: true, isMobile: true }) })
    await context.addCookies(["pb-dev-session=rows", `pb-workspace=${space}`].map((c) => ({ name: c.split("=")[0], value: c.split("=")[1], url: "http://127.0.0.1:3171" })))
    const page = await context.newPage()
    try {
      await page.goto("http://127.0.0.1:3171" + path, { timeout: 120000, waitUntil: "domcontentloaded" })
      await waitForPage(page, name)
      const m = await measure(page, name, width)
      console.log(`MEASURE ${name} ${width} ${JSON.stringify(m)}`)
      // The tunnel screenshot is taken with the title hovered so its pencil is visible.
      if (name === "tunnel") await page.locator("[data-link-header] h1").first().hover().catch(() => {})
      await page.waitForTimeout(150)
      await page.screenshot({ path: `/tmp/dec/new/${name}-${width}.png`, fullPage: true })
      console.log(`SHOT ${name} ${width}`)
    } catch (e) {
      console.log(`FAIL ${name} ${width} error ${String(e.message).split("\n")[0]}`)
      await page.screenshot({ path: `/tmp/dec/new/${name}-${width}-error.png`, fullPage: true }).catch(() => {})
    }
    await context.close()
  }
}))
await browser.close()
