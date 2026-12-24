// Browser check for F7-06. Paste into the console of a signed-in tab on /tunnels (Personal
// workspace) with a service listening on the machine (set window.__port, default 18088; the
// machine is the dialog's default, or the one named in window.__machine). Creates a tunnel that ends after 1 hour from the New tunnel dialog, checks the
// list (address, forwards-to, end time, Live), deletes it from the row menu and checks the server
// ends it, and leaves nothing running. The address stays in `window.__tunnelAddress` so a caller can
// confirm from outside the page (curl) that it served before the end and no longer serves after. Prints the steps.
;(async () => {
  const port = window.__port ?? "18088"
  delete window.__port
  // The machine to create it on (its name); without it the dialog's default machine is used.
  const wantedMachine = window.__machine
  delete window.__machine
  // `window.__keep = true` leaves the live tunnel running (its id in `window.__tunnelId`) for a following check.
  const keep = window.__keep
  delete window.__keep
  const steps = []
  const pass = (step, ok, detail = "") => steps.push({ step, ok, detail })
  // Steps so far, readable while a long check runs or if it throws: window.__checkSteps.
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
  const main = () => document.querySelector("main main") ?? document.querySelector("main")
  const dialog = () => document.querySelector("[role=dialog], [role=alertdialog]")
  const button = (label, root = main()) =>
    [...root.querySelectorAll("button")].find((b) => b.textContent.trim() === label)
  // The console is reached over a tunnel that drops a request now and then; retry reads.
  const get = async (path) => {
    for (let attempt = 0; ; attempt++) {
      try {
        return (await (await fetch(`/api/v1/${path}`)).json()).data
      } catch (error) {
        if (attempt >= 4) throw error
        await new Promise((resolve) => setTimeout(resolve, 600))
      }
    }
  }
  const tunnels = async () => (await get("tunnels?workspace=personal")).items
  const before = new Set((await tunnels()).map((t) => t.id))
  const pick = async (field, wanted) => {
    ;[...dialog().querySelectorAll("button")].find((b) => b.getAttribute("aria-label")?.startsWith(field))?.click()
    const option = await until(() =>
      [...document.querySelectorAll("[role=menuitemradio], [role=option]")].find((o) =>
        o.textContent.trim().startsWith(wanted),
      ),
    )
    option?.click()
    await sleep(300)
    return Boolean(option)
  }

  button("New tunnel")?.click()
  const create = await until(() => dialog()?.querySelector("#tunnel-port"))
  pass("New tunnel dialog opens", Boolean(create))
  if (!create) return steps
  if (wantedMachine)
    pass(
      "the tunnel's machine is the chosen one",
      (await pick("Machine", wantedMachine)) && dialog().innerText.includes(wantedMachine),
      wantedMachine,
    )
  pass("it can end by itself", await pick("Keep it running", "1 hour"))
  type(create, port)
  await sleep(300)
  button("Create tunnel", dialog())?.click()
  const live = await until(() => /is live\s+(\S+)/.exec(dialog()?.innerText ?? "")?.[1], 90000)
  pass("dialog reports the tunnel live with its address", Boolean(live), live ?? "")
  if (!live) return steps
  window.__tunnelAddress = live
  const created = await until(async () => (await tunnels()).find((t) => !before.has(t.id)))
  pass("server has one new tunnel, with an end", Boolean(created?.expires_at))
  button("Done", dialog())?.click()
  await sleep(800)
  const row = await until(() => [...main().querySelectorAll("tr")].find((tr) => tr.innerText.includes(live)))
  pass(
    "list shows the address, forwards-to and an end time",
    Boolean(row) && row.innerText.includes(`localhost:${port}`) && /ends in \d+ (minute|hour)/.test(row.innerText),
    row?.innerText.replace(/\s+/g, " ").trim() ?? "",
  )
  const reach = () =>
    fetch(`https://${live}/`, { mode: "no-cors", cache: "no-store" }).then(
      () => true,
      () => false,
    )
  pass("the address answers", Boolean(await until(reach, 30000)))
  pass("status becomes Live", Boolean(await until(() => row?.querySelector('[aria-label="Live"]') != null, 30000)))
  window.__tunnelId = created?.id
  if (keep) return steps

  const actions = [...main().querySelectorAll("button")].find(
    (b) => b.getAttribute("aria-label") === `Actions for ${created?.name}`,
  )
  actions?.click()
  const remove = await until(() =>
    [...document.querySelectorAll("[role=menuitem]")].find((i) => /Delete tunnel/.test(i.textContent)),
  )
  remove?.click()
  const confirm = await until(() => dialog())
  const typed = await until(() => confirm?.querySelector("input"))
  pass("delete asks for the tunnel's name", Boolean(typed))
  if (typed) type(typed, created.name)
  await sleep(300)
  ;[...(confirm?.querySelectorAll("button") ?? [])].find((b) => /^Delete/.test(b.textContent.trim()))?.click()
  pass(
    "server deletes the tunnel",
    Boolean(await until(async () => !(await tunnels()).some((t) => t.id === created?.id))),
  )
  pass(
    "the tunnel leaves the list",
    Boolean(await until(() => ![...main().querySelectorAll("tr")].some((tr) => tr.innerText.includes(live)))),
  )
  return steps
})()
