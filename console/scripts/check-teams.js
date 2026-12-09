// Browser check for F12-07. Paste into the console of a signed-in tab on /team (Personal
// workspace; select Personal first with `document.cookie = "pb-workspace=personal; Path=/"` and a
// reload, since a selected team opens its page instead of the list). Opens the team named by `window.__team` (default paperboat-smoke-paid), compares the
// page with `GET /v1/teams/{id}` (members, roles, seats), exercises the invite dialog without
// sending anything (invalid address, seat shortfall with the Add seats link), renames the team and
// restores the name, and opens the member menu and the delete dialog without confirming either.
// It changes nothing that is left behind. Prints the steps.
;(async () => {
  const saved = {}
  // A dropped request must not leave the team renamed or its approval setting flipped: whatever the
  // check changed is put back through the API when it ends, even when it throws.
  const restoreTeam = async () => {
    if (!saved.id) return
    const call = async (fields) => {
      const current = (await (await fetch(`/api/v1/teams/${saved.id}`, { signal: AbortSignal.timeout(8000) })).json())
        .data
      return fetch(`/api/v1/teams/${saved.id}/actions`, {
        method: "POST",
        headers: { "content-type": "application/json" },
        body: JSON.stringify({
          operation_id: crypto.randomUUID().replace(/-/g, ""),
          expected_generation: current.generation,
          ...fields,
        }),
      })
    }
    const now = (await (await fetch(`/api/v1/teams/${saved.id}`, { signal: AbortSignal.timeout(8000) })).json()).data
    if ((now.display_name || now.name) !== saved.name) await call({ action: "rename", name: saved.name })
    if (now.approve_new_machines !== saved.approve)
      await call({ action: "machine_approval", approve_new_machines: saved.approve })
    if (Boolean(now.allow_private_access) !== saved.privateAccess)
      await call({ action: "private_access", allow_private_access: saved.privateAccess })
  }
  try {
    return await (async () => {
      const teamId = window.__team ?? "paperboat-smoke-paid"
      delete window.__team
      const steps = []
      const pass = (step, ok, detail = "") => steps.push({ step, ok, detail })
      // Steps so far, readable while a long check runs or if it throws: window.__checkSteps.
      window.__checkSteps = steps
      const sleep = (ms) => new Promise((resolve) => setTimeout(resolve, ms))
      const until = async (test, ms = 15000) => {
        const end = Date.now() + ms
        while (Date.now() < end) {
          const found = await test()
          if (found) return found
          await sleep(200)
        }
        return null
      }
      const type = (input, text) => {
        const prototype =
          input instanceof HTMLTextAreaElement ? HTMLTextAreaElement.prototype : HTMLInputElement.prototype
        Object.getOwnPropertyDescriptor(prototype, "value").set.call(input, text)
        input.dispatchEvent(new Event("input", { bubbles: true }))
      }
      const main = () => document.querySelector("main main") ?? document.querySelector("main")
      const button = (root, test) => [...root.querySelectorAll("button")].find((b) => test(b.textContent.trim(), b))
      const dialog = () => document.querySelector("[role=dialog], [role=alertdialog]")
      const close = async () => {
        const d = dialog()
        const x = d && button(d, (text) => text === "Close" || text === "Cancel")
        x?.click()
        await sleep(500)
      }
      // The console is reached over a tunnel that drops a request now and then; retry reads.
      const get = async (path) => {
        for (let attempt = 0; ; attempt++) {
          try {
            return (await (await fetch(`/api/v1/${path}`, { signal: AbortSignal.timeout(8000) })).json()).data
          } catch (error) {
            if (attempt >= 4) throw error
            await new Promise((resolve) => setTimeout(resolve, 600))
          }
        }
      }

      const list = await until(() => (main()?.innerText.includes("Your teams") ? main() : null))
      pass("teams list shown with Create team", Boolean(list) && Boolean(button(main(), (t) => t === "Create team")))
      const row = list && button(main(), (t) => t.includes(teamId))
      pass("retained team listed with the owner role", Boolean(row) && /Owner/.test(row?.textContent ?? ""))
      if (!row) return steps
      row.click()

      const opened = await until(() => main()?.innerText.includes("Danger zone"))
      pass("team page opens", Boolean(opened))
      if (!opened) return steps
      const team = await get(`teams/${encodeURIComponent(teamId)}`)
      team.members = (await get(`teams/${encodeURIComponent(teamId)}/members?limit=200`)).items
      Object.assign(saved, {
        id: teamId,
        name: team.display_name || team.name,
        approve: team.approve_new_machines,
        privateAccess: Boolean(team.allow_private_access),
      })
      const active = team.members.filter((member) => member.active)
      const billing = await get(`billing/workspaces/teams/${encodeURIComponent(teamId)}`)
      // The page counts "1 member" / "2 members"; the seat line arrives with the billing query, after the
      // rest of the page. Read the header once it shows what the server says, not when "Danger zone" appears.
      const count = `${active.length} ${active.length === 1 ? "member" : "members"}`
      const seatCount = (n) => n.toLocaleString("en-US")
      const seatLine = billing?.seats_bought ? `${seatCount(billing.seats_used)} of ${seatCount(billing.seats_bought)} seats used` : null
      const header =
        (await until(() => {
          const text = main().innerText
          return text.includes(count) && (!seatLine || text.includes(seatLine)) ? text : null
        })) ?? main().innerText
      pass("member count matches the server", header.includes(count), `${count} expected`)
      const names = active.map((member) => member.email)
      pass(
        "every active member listed with an email",
        names.every((email) => header.includes(email)),
      )
      const owners = active.filter((member) => member.role === "owner")
      pass("owner shown as You with the Owner role", owners.length === 1 && /You[\s\S]*Owner/.test(header))
      pass("the team's billing answers", Boolean(billing?.seats_bought), `seats_bought=${billing?.seats_bought}`)
      const seats = header.match(/([\d,]+) of ([\d,]+) seats used/)
      pass("the seat line names no seat cap", !/seats used \(of/.test(header))
      pass("seats used and bought shown", Boolean(seats) === Boolean(seatLine), seats?.[0] ?? "no seat line")
      if (billing && seats) {
        pass(
          "seats match billing",
          Number(seats[1].replaceAll(",", "")) === billing.seats_used && Number(seats[2].replaceAll(",", "")) === billing.seats_bought,
        )
      }

      // Invite dialog: nothing is sent.
      button(main(), (t) => t === "Invite members").click()
      const email = await until(() => document.getElementById("invite-emails"))
      pass("invite dialog opens", Boolean(email))
      if (email) {
        type(email, "not-an-email")
        await sleep(300)
        pass("invalid address is flagged", /Not an email: not-an-email/.test(dialog().innerText))
        pass("send is disabled for an invalid address", button(dialog(), (t) => /^Send invitation/.test(t)).disabled)
        type(email, "test-check@example.test")
        await sleep(300)
        const free = seats ? Number(seats[2]) - Number(seats[1]) : 0
        // The seat count arrives with the billing query, a moment after the dialog opens.
        const sentence = await until(() => {
          const text = dialog().innerText
          return (free === 0 ? /need 1 more seat/ : new RegExp(`${free} free seat`)).test(text) ? text : null
        }, 5000)
        pass(
          free === 0 ? "seat shortfall named, Add seats offered" : "free seats stated",
          Boolean(sentence) &&
            (free !== 0 ||
              [...dialog().querySelectorAll("a, button")].some((e) => e.textContent.trim() === "Add seats")),
          sentence ? "" : dialog().innerText.replace(/\s+/g, " "),
        )
        await close()
      }

      // Rename and restore.
      const input = [...main().querySelectorAll("input")].find(
        (i) => i.value === (team.display_name || team.name || teamId),
      )
      if (input) {
        const original = input.value
        type(input, `${original}-check`)
        await sleep(200)
        button(main(), (t) => t === "Save").click()
        await sleep(2500)
        const after = await get(`teams/${encodeURIComponent(teamId)}`)
        pass("rename saved on the server", (after.display_name || after.name) === `${original}-check`)
        const again = await until(() =>
          [...main().querySelectorAll("input")].find((i) => i.value === `${original}-check`),
        )
        type(again, original)
        const save = await until(() => {
          const b = button(main(), (t) => t === "Save")
          return b && !b.disabled ? b : null
        })
        save?.click()
        await sleep(2500)
        const restored = await until(async () => {
          const now = await get(`teams/${encodeURIComponent(teamId)}`)
          return (now.display_name || now.name) === original
        })
        pass("name restored", Boolean(restored))
      } else {
        pass("settings show the team name", false)
      }

      // Approve new machines: shown for owners/admins, flips on the server and is restored.
      const toggle = main().querySelector('[role="switch"][aria-label="Approve new machines"]')
      pass("Approve new machines switch is shown", Boolean(toggle))
      if (toggle) {
        const current = (await get(`teams/${encodeURIComponent(teamId)}`)).approve_new_machines
        pass(
          "switch shows the server's value",
          toggle.getAttribute("aria-checked") === String(Boolean(current)),
          `server=${current}`,
        )
        toggle.click()
        const flipped = await until(
          async () => (await get(`teams/${encodeURIComponent(teamId)}`)).approve_new_machines === !current,
        )
        pass("turning it off/on is saved on the server", Boolean(flipped))
        // Restore only once the page shows the new value and the switch can be used again.
        await until(() => {
          const now = main().querySelector('[role="switch"][aria-label="Approve new machines"]')
          return now && !now.hasAttribute("data-disabled") && now.getAttribute("aria-checked") === String(!current)
        })
        ;(main().querySelector('[role="switch"][aria-label="Approve new machines"]') ?? toggle).click()
        pass(
          "switch restored",
          Boolean(
            await until(
              async () => (await get(`teams/${encodeURIComponent(teamId)}`)).approve_new_machines === current,
            ),
          ),
        )
      }
      // Allow private access (team-level): shown, matches the server, saved and restored.
      const privateSwitch = () => main().querySelector('[role="switch"][aria-label="Allow private access"]')
      pass("Allow private access switch is shown", Boolean(privateSwitch()))
      if (privateSwitch()) {
        const before = Boolean((await get(`teams/${encodeURIComponent(teamId)}`)).allow_private_access)
        pass(
          "it shows the server's value",
          privateSwitch().getAttribute("aria-checked") === String(before),
          `server=${before}`,
        )
        privateSwitch().click()
        const changed = await until(
          async () => Boolean((await get(`teams/${encodeURIComponent(teamId)}`)).allow_private_access) === !before,
        )
        pass("turning it on/off is saved on the server", Boolean(changed))
        await until(() => {
          const now = privateSwitch()
          return now && !now.hasAttribute("data-disabled") && now.getAttribute("aria-checked") === String(!before)
        })
        privateSwitch()?.click()
        pass(
          "private access setting restored",
          Boolean(
            await until(
              async () => Boolean((await get(`teams/${encodeURIComponent(teamId)}`)).allow_private_access) === before,
            ),
          ),
        )
      }
      const waiting = main().innerText.includes("Machines waiting")
      const requests = (await get(`teams/${encodeURIComponent(teamId)}`)).machine_requests ?? []
      pass(
        "Machines waiting appears exactly when there are requests",
        waiting === requests.length > 0,
        `${requests.length} requests`,
      )

      // Member menu opens (no action taken). The owner has no actions on themselves, so a team of one
      // owner has no member menu; the menu is exercised when another member exists.
      const actions = [...main().querySelectorAll("button")].find((b) =>
        b.getAttribute("aria-label")?.startsWith("Actions for"),
      )
      if (active.length === 1) {
        pass("a team of one owner has no member menu", !actions)
      } else if (actions) {
        actions.click()
        const menu = await until(() => document.querySelector("[role=menu]"))
        pass(
          "member menu offers transfer and remove",
          Boolean(menu) && /Transfer ownership/.test(menu.innerText) && /Remove from team/.test(menu.innerText),
          menu?.innerText.replace(/\s+/g, " ") ?? "",
        )
        document.dispatchEvent(new KeyboardEvent("keydown", { key: "Escape", bubbles: true }))
        await sleep(500)
      } else {
        pass("member menu present", false)
      }

      // Delete dialog needs the team name typed; cancelled.
      const del = [...main().querySelectorAll("button")].filter((b) => b.textContent.trim() === "Delete team").at(-1)
      del.click()
      const confirmation = await until(() => dialog())
      pass("delete asks for confirmation", Boolean(confirmation))
      if (confirmation) {
        const confirmButton = button(confirmation, (t) => /^Delete team$/.test(t))
        pass("delete is disabled until the name is typed", !confirmButton || confirmButton.disabled)
        await close()
      }
      const still = await get(`teams/${encodeURIComponent(teamId)}`)
      pass("team still exists", Boolean(still?.team_id ?? still?.id ?? still))
      return steps
    })()
  } finally {
    await restoreTeam().catch(() => {})
  }
})()
