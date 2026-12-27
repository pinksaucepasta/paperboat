// Browser check for F15-06 (Logs). Paste into the console of a signed-in tab on /logs (any workspace).
// Activity view: the old /activity address lands on /logs; the feed lists events (tr[data-log-row]) newest
// first, every row has a time, an actor and a written phrase (no raw event codes); the retention line
// (data-logs-retention) says how long the plan keeps them; a row opens its drawer (data-log-drawer) with every field;
// the search narrows the list and clearing it brings the feed back. Set `window.__expect` to phrase
// fragments (for example ["added the domain"]) that real, recent events must show.
// Network view: it renders (connections, "No connections yet" or the plan upgrade state, never an error), and a Free
// workspace (the personal one, when the server says the plan has no flow logs) shows the upgrade state. Prints the steps.
;(async () => {
  const steps = []
  const pass = (step, ok, detail = "") => steps.push({ step, ok, detail })
  // Steps so far, readable while a long check runs or if it throws: window.__checkSteps.
  window.__checkSteps = steps
  const sleep = (ms) => new Promise((resolve) => setTimeout(resolve, ms))
  const until = async (test, ms = 15000) => {
    for (let waited = 0; waited < ms; waited += 200) {
      const found = test()
      if (found) return found
      await sleep(200)
    }
    return null
  }
  const type = (input, text) => {
    Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value").set.call(input, text)
    input.dispatchEvent(new Event("input", { bubbles: true }))
  }
  const place = () => document.querySelector("[data-logs-view]")
  const view = () => place()?.getAttribute("data-logs-view")
  const rows = () => [...document.querySelectorAll("tr[data-log-row]")]
  const cell = (row, index) => row.children[index]?.textContent.replace(/\s+/g, " ").trim() ?? ""
  // Activity columns: Time, Actor, Event (with what it is about), Machine.
  const actor = (row) => cell(row, 1)
  const phrase = (row) => cell(row, 2)
  const target = (row) => cell(row, 3)
  const timeOf = (row) => row.querySelector("time")?.getAttribute("datetime") ?? ""
  const toggle = (name) =>
    [...(place()?.querySelectorAll("button") ?? [])].find((button) => button.textContent.trim() === name)
  const expected = window.__expect ?? []
  delete window.__expect

  // The old address still lands on the Logs place.
  try {
    const old = await fetch("/activity", { credentials: "same-origin" })
    pass("/activity redirects to /logs", old.redirected && new URL(old.url).pathname === "/logs", old.url)
  } catch (error) {
    pass("/activity redirects to /logs", false, String(error))
  }

  try {
    const tab = await fetch("/machines/x/activity", { credentials: "same-origin" })
    pass(
      "a machine's /activity redirects to its logs",
      tab.redirected && new URL(tab.url).pathname.startsWith("/machines/x/logs"),
      tab.url,
    )
  } catch (error) {
    pass("a machine's /activity redirects to its logs", false, String(error))
  }

  const opened = await until(() => (view() ? true : null))
  pass("the Logs place renders", Boolean(opened))
  if (!opened) return steps
  if (view() !== "activity") toggle("Activity")?.click()
  pass("opens on the Activity view", Boolean(await until(() => (view() === "activity" ? true : null))), String(view()))

  const loaded = await until(() => rows().length > 0 || null)
  pass("feed lists events", Boolean(loaded), `${rows().length} rows`)
  const retention = await until(() => document.querySelector("[data-logs-retention]"))
  const days = Number(retention?.getAttribute("data-logs-retention"))
  /** What the ⓘ in the Time column's title says; it is closed again. */
  const aboutLogs = async () => {
    const tip = [...document.querySelectorAll("[data-logs-retention] button")].find((el) => el.checkVisibility())
    tip?.click()
    const text = (await until(() => document.querySelector("[data-slot=popover-content]")))?.textContent ?? ""
    tip?.click()
    await until(() => (document.querySelector("[data-slot=popover-content]") ? null : true))
    return text
  }
  const about = await aboutLogs()
  pass(
    "the Time column's ⓘ says how long events are kept",
    Number.isInteger(days) && days > 0 && about.includes(`Kept for ${days} days`),
    `${days} days: ${about || "missing"}`,
  )
  if (!loaded) return steps

  const times = rows().map((row) => Date.parse(timeOf(row)))
  pass("rows have valid times", times.every(Number.isFinite))
  // A failure names the pair, so it can be looked up in the audit log.
  // two events written at once by two requests may be listed either way round: only a second or more is out of order
  const late = times.findIndex((time, index) => index > 0 && time - times[index - 1] >= 1000)
  const named = (index) => `${timeOf(rows()[index])} ${phrase(rows()[index]).slice(0, 60)}`
  pass(
    "newest first",
    late < 0,
    late < 0 ? "" : `row ${late + 1} is newer than the row above: ${named(late - 1)} | then ${named(late)}`,
  )
  pass(
    "every row has an actor and a phrase",
    rows().every((row) => actor(row).length > 0 && phrase(row).length > 3),
  )
  // The server's phrase is words; an event code ("machine.access_started") is a missing catalog entry.
  const raw = rows()
    .map(phrase)
    .filter((line) => /\b[a-z]+(_[a-z]+)*\.[a-z_.]+\b/.test(line))
  pass("no raw event codes in phrases", raw.length === 0, raw.slice(0, 3).join(" | "))
  for (const fragment of expected) {
    pass(
      `shows "${fragment}"`,
      rows().some((row) => phrase(row).includes(fragment)),
    )
  }

  // A row opens its drawer with every field; Escape closes it.
  const first = rows()[0]
  first.querySelector("button")?.click()
  const drawer = await until(() => document.querySelector("[data-log-drawer]"))
  pass("a row opens its drawer", Boolean(drawer))
  if (drawer) {
    const body = drawer.textContent.replace(/\s+/g, " ")
    pass(
      "the drawer shows the time, actor, event code, area and result",
      ["Time", "Actor", "Event", "Area", "Result"].every((label) => body.includes(label)) &&
        /[a-z_]+\.[a-z_.]+/.test(body),
      body.slice(0, 120),
    )
    pass(
      "the drawer offers Copy JSON, events like this and connections",
      ["Show events like this", "Show connections"].every((label) => body.includes(label)) &&
        Boolean(drawer.querySelector('[aria-label="Copy JSON"]')),
    )
    document.dispatchEvent(new KeyboardEvent("keydown", { key: "Escape", bubbles: true }))
    const closed = await until(() => (document.querySelector("[data-log-drawer]") ? null : true))
    pass("Escape closes the drawer", Boolean(closed))
  }

  // Search narrows the list to matching rows, and clearing it brings the feed back.
  const search = document.querySelector('main input[placeholder*="earch"]')
  const probeRow = rows().find((row) => target(row).length >= 4)
  const probe = probeRow && target(probeRow)
  if (search && probe) {
    const before = rows().length
    type(search, probe)
    await sleep(1200)
    const narrowed = rows()
    pass(
      "search narrows the feed",
      narrowed.length > 0 &&
        narrowed.length <= before &&
        narrowed.every((row) => row.textContent.toLowerCase().includes(probe.toLowerCase())),
      `${narrowed.length}/${before} for "${probe}"`,
    )
    type(search, "")
    await sleep(1200)
    pass("clearing search restores the feed", rows().length >= narrowed.length)
  } else {
    pass("search field present", Boolean(search))
  }

  // Network view: it renders in whatever state the plan and the data give it, never as an error.
  toggle("Network")?.click()
  const network = await until(() => (view() === "network" ? true : null))
  pass("the Network view opens", Boolean(network), String(view()))
  const settled = await until(
    () =>
      document.querySelector("[data-logs-upgrade]") ||
      rows().length > 0 ||
      /No connections yet|Nothing matches these filters/.test(place()?.textContent ?? "") ||
      /Couldn.t load connections/.test(place()?.textContent ?? "") ||
      null,
    20000,
  )
  const upgrade = Boolean(document.querySelector("[data-logs-upgrade]"))
  const failed = /Couldn.t load connections/.test(place()?.textContent ?? "")
  pass(
    "the Network view shows connections, an empty state or the plan upgrade, not an error",
    Boolean(settled) && !failed,
    upgrade ? "upgrade" : failed ? "load error" : `${rows().length} rows`,
  )
  if (!upgrade && !failed && rows().length) {
    const head = [...document.querySelectorAll("thead th")].map((th) => th.textContent.trim())
    pass(
      "connection columns",
      ["Time", "Source", "Destination", "Protocol", "Result"].every((name) => head.includes(name)),
      head.join(", "),
    )
    rows()[0].querySelector("button")?.click()
    const flow = await until(() => document.querySelector("[data-log-drawer]"))
    pass("a connection opens its drawer", Boolean(flow))
    document.dispatchEvent(new KeyboardEvent("keydown", { key: "Escape", bubbles: true }))
    await until(() => (document.querySelector("[data-log-drawer]") ? null : true))
  }
  if (!upgrade && !failed) {
    pass("the Network view says when connections appear", /within about 5 minutes/.test(await aboutLogs()))
  }

  // A Free workspace has no flow logs: when the server says so for the personal workspace, its Network view is the
  // upgrade state, not an error and not an empty list.
  const before = document.cookie.match(/(?:^|;\s*)pb-workspace=([^;]+)/)?.[1] ?? "personal"
  try {
    const personal = await fetch("/api/v1/flows?workspace=personal&limit=1", { credentials: "same-origin" })
    const code = personal.ok ? "" : ((await personal.json().catch(() => ({}))).error?.code ?? "")
    if (personal.status === 409 && code === "plan_required") {
      document.cookie = "pb-workspace=personal; Path=/; SameSite=Lax"
      window.dispatchEvent(new Event("focus")) // the workspace store looks at the cookie again
      await until(() => (document.cookie.includes("pb-workspace=personal") && place() ? true : null))
      await sleep(500)
      toggle("Network")?.click()
      const shown = await until(() => document.querySelector("[data-logs-upgrade]"), 20000)
      pass("a Free workspace's Network view shows the upgrade state", Boolean(shown), String(view()))
      pass("the upgrade state links to Billing", Boolean(shown?.querySelector('a[href="/billing"]')))
    } else {
      pass(
        "the personal workspace's flow logs answer (no upgrade state expected)",
        personal.ok,
        `${personal.status} ${code}`.trim(),
      )
    }
  } finally {
    document.cookie = `pb-workspace=${before}; Path=/; SameSite=Lax`
    window.dispatchEvent(new Event("focus"))
  }
  return steps
})()
