// Browser check for F17-03..06. Paste into the console of a signed-in tab on
// /tunnels/<id>/inspect for a live one you own (machine with the inspector capability).
// Set window.__tunnelHost to its host to let the check send traffic to it.
// Checks: the page connects, capture can be turned on, requests arrive live without
// duplicates, filters narrow the list, the detail pane shows headers in full and bodies, replay
// appears marked "Replay", pause stops updates, and Clear empties the list. Leaves capture
// as it found it. Prints the steps; they stay readable in window.__checkSteps.
;(async () => {
  const host = window.__tunnelHost
  const steps = []
  const pass = (step, ok, detail = "") => steps.push({ step, ok, detail })
  window.__checkSteps = steps
  const sleep = (ms) => new Promise((resolve) => setTimeout(resolve, ms))
  const until = async (test, ms = 20000) => {
    for (let waited = 0; waited < ms; waited += 250) {
      const found = await test()
      if (found) return found
      await sleep(250)
    }
    return null
  }
  const type = (input, text) => {
    Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value").set.call(input, text)
    input.dispatchEvent(new Event("input", { bubbles: true }))
  }
  const section = () => document.querySelector("[data-inspector-phase]")
  const state = () => document.querySelector("[data-inspector-state]")?.getAttribute("data-inspector-state")
  const button = (label, root = document) =>
    [...root.querySelectorAll("button")].find((b) => b.textContent.trim() === label)
  const rows = () => [...document.querySelectorAll("[data-capture-id]")]
  const ids = () => rows().map((row) => row.getAttribute("data-capture-id"))
  const listed = () =>
    rows()
      .map((row) =>
        [...row.cells]
          .map((cell) => cell.textContent)
          .join(" ")
          .slice(0, 60),
      )
      .join(" | ")
  const menuButton = () => document.querySelector('button[aria-label="More for all requests"]')
  const entry = (label) =>
    until(
      () => [...document.querySelectorAll("[role^=menuitem]")].find((item) => item.textContent.trim() === label),
      5000,
    )
  // Capture and Bodies are entries of the menu; it is closed again, so the next step finds the page.
  const isOn = async (label, wanted) => {
    menuButton()?.click()
    const item = await entry(label)
    const was = item?.getAttribute("aria-checked") === "true"
    if (item && wanted !== undefined && was !== wanted) {
      item.click()
      await until(async () => (await entry(label))?.getAttribute("aria-checked") === String(wanted))
    }
    const now = (await entry(label))?.getAttribute("aria-checked") === "true"
    if (menuButton()?.getAttribute("aria-expanded") === "true") menuButton().click()
    await until(() => !document.querySelector("[role=menu]"), 5000)
    return { was, now }
  }
  // Accept-Language is one of the few headers a no-cors fetch may set; it carries the tag so the
  // check can see a header value shown in full.
  // A no-cors fetch only rejects on a network error (DNS, TLS, edge); those are counted so a
  // request that never reached the tunnel is not mistaken for one the inspector missed.
  const unsent = []
  const hit = (path, headers = {}) =>
    fetch(`https://${host}${path}`, { mode: "no-cors", cache: "no-store", headers }).catch((error) => {
      unsent.push(`${path}: ${error.message}`)
    })

  const ready = await until(
    () => section() || ["Not allowed", "Machine offline", "Machine needs an update", "Tunnel ended"].includes(state()),
    30000,
  )
  pass("page connects or shows a clear state", Boolean(ready), state() ?? section()?.dataset.inspectorPhase ?? "")
  if (!section()) {
    // The check is run on a live tunnel the account owns: a state instead of the list is a failure.
    pass("inspector reaches the live list", false, state() ?? "no state")
    return (console.table(steps), steps)
  }
  await until(() => /^(on|off)$/.test(section()?.dataset.capture))
  const mayReplay = section()?.dataset.canReplay === "true"
  const capture = mayReplay && (await isOn("Capture", true))
  if (capture) pass("capture is on", capture.now)
  // Replay needs bodies (raw capture) on before the traffic.
  const bodies = mayReplay && (await isOn("Bodies", true))
  if (bodies) pass("bodies are on", bodies.now)
  if (!host) {
    pass("window.__tunnelHost set (needed to send traffic)", false)
    return (console.table(steps), steps)
  }
  const tag = `pbcheck-${Date.now()}`
  await hit(`/${tag}/a`, { "Accept-Language": `${tag}-lang` })
  await hit(`/${tag}/b?x=1`)
  const live = await until(() => rows().filter((row) => row.innerText.includes(tag)).length >= 2, 20000)
  pass("requests reach the tunnel", unsent.length === 0, unsent.join("; "))
  pass("requests arrive live", Boolean(live), live ? "" : `listed: ${listed() || "nothing"}`)
  // The rest needs those rows; stop here and leave capture on so the machine's own list can be read.
  if (!live) return (console.table(steps), steps)
  await sleep(3000)
  pass("no duplicate rows after several polls", new Set(ids()).size === ids().length, `${ids().length} rows`)

  const search = document.querySelector('input[placeholder="Search path, headers, body"]')
  if (!search) {
    pass("the page has the search field", false, "is this console older than the check?")
    return (console.table(steps), steps)
  }
  // The filter is a deferred value: it applies when React gets to it.
  type(search, `${tag}/b`)
  const narrowed = await until(() => rows().length === 1 && rows()[0].innerText.includes(`${tag}/b`), 5000)
  pass("search narrows the list", Boolean(narrowed), listed())
  type(search, "")
  await until(() => rows().length >= 2, 5000)
  type(search, "status:5xx")
  pass(
    "the status filter hides 2xx rows",
    Boolean(await until(() => rows().every((row) => /\b5\d\d\b/.test(row.innerText)), 5000)),
  )
  type(search, "")
  await until(() => rows().length >= 2, 5000)

  const target = await until(() => rows().find((row) => row.innerText.includes(`${tag}/a`)), 5000)
  target?.click()
  const detail = await until(() => document.querySelector("[data-capture-detail]"))
  const tab = (name) =>
    [...(detail?.querySelectorAll("[role=tab]") ?? [])].find((each) => each.textContent.trim() === name)
  tab("Request")?.click()
  const folded = await until(() =>
    [...(detail?.querySelectorAll("button") ?? [])].find((each) => /^Headers/.test(each.textContent.trim())),
  )
  if (folded?.getAttribute("aria-expanded") !== "true") folded?.click()
  pass(
    "header values are shown in full",
    Boolean(await until(() => detail?.innerText.includes(`${tag}-lang`), 5000)),
    `row ${target ? "found" : "missing"}: ${listed()}`,
  )
  const replay = detail && button("Replay", detail)
  if (replay) {
    const before = ids().length
    replay.click()
    const marked = await until(() => ids().length > before && rows().some((row) => /Replay/.test(row.innerText)), 20000)
    pass("replay appears in the list marked Replay", Boolean(marked))
  } else pass("replay button shown (needs the replay grant)", false)

  button("Pause")?.click()
  const paused = ids().length
  await hit(`/${tag}/paused`)
  await sleep(2500)
  pass("pause stops updates", ids().length === paused, `${paused} -> ${ids().length}: ${listed()}`)
  button("Resume")?.click()
  pass("resume brings in the paused request", Boolean(await until(() => ids().length > paused)))

  menuButton()?.click()
  ;(await entry("Clear"))?.click()
  const confirm = await until(() => document.querySelector("[role=alertdialog]"))
  if (confirm) button("Clear", confirm)?.click()
  pass("clear empties the list", Boolean(await until(() => state() === "No requests yet", 15000)))
  if (bodies && !bodies.was) await isOn("Bodies", false)
  if (capture && !capture.was) await isOn("Capture", false)
  console.table(steps)
  return steps
})()
