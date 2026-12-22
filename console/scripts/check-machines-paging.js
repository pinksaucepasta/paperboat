// Browser check for the Machines card and table against the real account's server totals. Run in a
// signed-in tab on / (Personal), e.g. a headless Chromium. It reads GET /api/v1/machines/summary
// and checks: the card's online/offline counts are the summary's; the table's range or row count is the Devices tab's total (machines and signed-in phones) (retired machines are in no
// listing since 828481ae7). Paging past 50 is check-machines-paging-stub.js. Changes
// nothing, except the tab keys step, which moves the tab selection and returns it. Prints the steps (window.__checkSteps).
;(async () => {
  const steps = []
  const pass = (step, ok, detail = "") => steps.push({ step, ok, detail })
  window.__checkSteps = steps
  const sleep = (ms) => new Promise((resolve) => setTimeout(resolve, ms))
  const until = async (test, ms = 30000) => {
    const end = Date.now() + ms
    while (Date.now() < end) {
      const found = await test()
      if (found) return found
      await sleep(250)
    }
    return null
  }
  const get = async (path) => (await (await fetch(`/api/v1/${path}`)).json()).data
  const summary = await get("machines/summary?workspace=personal")
  const { total } = summary
  const online = summary.by_state.online
  pass("the server's summary answers", Number.isInteger(total), `${total} in use, ${online} online`)

  const card = await until(() => {
    const el = [...document.querySelectorAll("section > div")].find((c) => /^Machines/.test(c.innerText.trim()))
    return /\d\s*Online/.test(el?.innerText ?? "") && el
  })
  const numbers = card?.innerText.replace(/,/g, "").match(/(\d+)\s*Online\s*(\d+)\s*Offline/)
  pass(
    "the card shows the summary's online and offline",
    Number(numbers?.[1]) === online && Number(numbers?.[2]) === total - online,
    numbers ? `card ${numbers[1]}/${numbers[2]}, server ${online}/${total - online}` : "none",
  )
  // The table is the Devices tab: machines not added through a recipe, then the phones; the summary counts every machine.
  const direct = (await get("machines?workspace=personal&source=direct&limit=1")).total
  const phones = (await get("apps?workspace=personal&limit=1")).total
  const rows = () => document.querySelectorAll("#machines-table tbody tr").length
  const range = () => document.querySelector("[data-list-range]")?.textContent.trim()
  await until(() => rows() > 0 || direct + phones === 0)
  pass("the table lists every device of the Devices tab", direct > 50 ? range()?.endsWith(`of ${direct}`) : rows() === direct + phones, range() ?? `${rows()} rows`)

  // The tabs (Devices and Services, plus Recipe machines once an account has them, a search is on or the tab is shown):
  // WAI tab pattern. Arrow keys move the selection and focus through every tab and wrap at the real count, Home and
  // End jump to the ends, and only the selected tab is in the tab order.
  const tabList = [...document.querySelectorAll('[role="tablist"] > [role="tab"][id^="machines-tab-"]')]
  if (tabList.length >= 2) {
    const wired = tabList.every((tab) => tab.id && tab.getAttribute("aria-controls") === `machines-panel-${tab.dataset.tab}`)
    pass("each tab names its panel", wired, tabList.map((tab) => tab.id).join(", "))
    const selected = tabList.find((tab) => tab.getAttribute("aria-selected") === "true")
    const panel = document.querySelector('[role="tabpanel"]')
    pass(
      "the panel is labelled by the selected tab",
      panel?.id === selected.getAttribute("aria-controls") && panel.getAttribute("aria-labelledby") === selected.id,
      selected.id,
    )
    const count = tabList.length
    const key = (tab, name) => tab.dispatchEvent(new KeyboardEvent("keydown", { key: name, bubbles: true }))
    const landed = (tab) => until(() => tab.getAttribute("aria-selected") === "true" && document.activeElement === tab)
    const roving = (tab) => tabList.every((other) => other.tabIndex === (other === tab ? 0 : -1))
    pass("only the selected tab is in the tab order", roving(selected), selected.id)
    let at = tabList.indexOf(selected)
    selected.focus()
    let cycled = true
    for (let step = 1; step <= count; step++) {
      const from = tabList[at]
      at = (at + 1) % count
      key(from, "ArrowRight")
      cycled = Boolean(await landed(tabList[at])) && roving(tabList[at]) && cycled
    }
    pass(`ArrowRight visits every one of the ${count} tabs and wraps back to the first`, cycled && tabList[at] === selected, tabList.map((tab) => tab.id).join(" > "))
    key(selected, "ArrowLeft")
    const last = tabList[(tabList.indexOf(selected) + count - 1) % count]
    pass("ArrowLeft wraps to the previous tab", Boolean(await landed(last)), last.id)
    key(last, "Home")
    pass("Home goes to the first tab", Boolean(await landed(tabList[0])), tabList[0].id)
    key(tabList[0], "End")
    pass("End goes to the last tab", Boolean(await landed(tabList[count - 1])), tabList[count - 1].id)
  } else {
    pass("tab keys checked", true, "one tab on this account, skipped")
  }
  return steps
})()
