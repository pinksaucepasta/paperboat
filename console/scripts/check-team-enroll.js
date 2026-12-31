// Browser check of the default access shown while a machine enrolls into a team. Paste into a signed-in tab on /machines
// of an account with a team. Prints the steps (window.__checkSteps).
;(async () => {
  const steps = []
  const pass = (step, ok, detail = "") => steps.push({ step, ok, detail })
  window.__checkSteps = steps
  const sleep = (ms) => new Promise((resolve) => setTimeout(resolve, ms))
  const until = async (test, ms = 15000) => {
    const end = Date.now() + ms
    while (Date.now() < end) {
      const found = await test()
      if (found) return found
      await sleep(250)
    }
    return null
  }
  const get = async (path) => (await (await fetch(`/api/v1/${path}`)).json()).data
  const dialog = () => document.querySelector("[role=dialog]")
  const note = () => dialog()?.querySelector("[data-new-machine-access]")
  const radio = (name) => [...document.querySelectorAll("[role=option]")].find((r) => r.textContent.includes(name))

  const workspaces = (await get("workspaces")).items
  const team = workspaces.find((w) => w.kind === "team")
  pass("the account has a team to enroll into", Boolean(team), team?.name ?? "")
  if (!team) return steps

  const realFetch = window.fetch
  const enrollments = []
  window.fetch = async (input, init) => {
    const response = await realFetch(input, init)
    const url = typeof input === "string" ? input : String(input.url ?? input)
    if (init?.method === "POST" && /\/machine-enrollments$/.test(url))
      response
        .clone()
        .json()
        .then((body) => enrollments.push((body.data ?? body).id))
        .catch(() => {})
    return response
  }
  try {
    const add = await until(() =>
      [...document.querySelectorAll("button")].find((b) => b.textContent.trim() === "Add machine"),
    )
    pass("Add machine is on the page", Boolean(add))
    add.click()
    // The destination is a dropdown ("Workspace") of the dialog; its items live outside the dialog's own element.
    const press = (element) => {
      for (const type of ["pointerdown", "mousedown", "pointerup", "mouseup"])
        element.dispatchEvent(
          new (type.startsWith("pointer") ? PointerEvent : MouseEvent)(type, {
            bubbles: true,
            button: 0,
            pointerType: "mouse",
          }),
        )
      element.click()
    }
    const choose = async (name) => {
      const trigger = await until(() => dialog()?.querySelector('button[aria-label="Workspace"]'))
      if (!trigger) return false
      press(trigger)
      const item = await until(() => radio(name))
      if (item) press(item)
      await until(() => !radio(name), 5000)
      return Boolean(item)
    }
    await until(() => dialog()?.querySelector('button[aria-label="Workspace"]'))
    pass("no line about access while Personal is chosen", !note())

    pass("the dialog offers the team", await choose(team.name))
    const shown = await until(() => note()?.dataset.newMachineAccess === "" && note())
    const text = shown?.innerText.replace(/\s+/g, " ") ?? ""
    pass("choosing the team shows who can use the machine", Boolean(shown), text)
    // What it must say is the server's own answer for a machine added now.
    const explained = await realFetch(`/api/v1/workspaces/${encodeURIComponent(team.id)}/policy/explain`, {
      method: "POST",
      headers: { "content-type": "application/json" },
      body: JSON.stringify({ new_machine: true }),
    })
    const access = (await explained.json()).data?.new_machine
    pass("the server says who can use it", Boolean(access), JSON.stringify(access))
    const some = access?.people === undefined ? access?.you : access.people > 0
    pass(
      "it says what the server says",
      some
        ? /by the team’s access policy/.test(text) && !/yet/.test(text)
        : /(Nobody|Not you) yet/.test(text) && /owner or admin/.test(text) && /Machine access/.test(text),
    )

    await choose("Personal")
    pass("choosing Personal removes the line", Boolean(await until(() => !note())))

    document.dispatchEvent(new KeyboardEvent("keydown", { key: "Escape", bubbles: true }))
    pass("closing the dialog closes it", Boolean(await until(() => !dialog())))
    const cancelled = await until(async () => {
      const states = await Promise.all(enrollments.map(async (id) => (await get(`machine-enrollments/${id}`)).state))
      return enrollments.length > 0 && states.every((state) => state === "cancelled") && states
    }, 20000)
    const states = await Promise.all(enrollments.map(async (id) => (await get(`machine-enrollments/${id}`)).state))
    pass("every unused enrollment is cancelled on the server", Boolean(cancelled), states.join(", "))
  } finally {
    window.fetch = realFetch
  }
  return steps
})()
