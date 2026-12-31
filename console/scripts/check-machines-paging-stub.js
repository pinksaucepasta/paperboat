// Browser check for the Machines table's pages, without a large real account. Run in a signed-in
// tab on / (Personal), e.g. a headless Chromium. It stubs this tab's fetch of GET /api/v1/machines
// (130 machines in use by default, 12 more with ?state=revoked, cloned from one real record,
// honouring limit, cursor, state and q) and GET /api/v1/machines/summary, both in the documented
// OpenAPI shapes (the console rejects any other answer), waits
// for the table's next refresh, and checks: the card's online/offline; pages of 50 with the range
// "1–50 of 130", Next to page 3 ("101–130 of 130"), Previous; the page in the URL and a ?page=3 deep
// link; a new search starts at page 1; Status → Revoked lists the 12 revoked. Changes nothing on
// the server; reload the tab afterwards. Prints the steps (window.__checkSteps).
;(async () => {
  const steps = []
  const pass = (step, ok, detail = "") => steps.push({ step, ok, detail })
  window.__checkSteps = steps
  const sleep = (ms) => new Promise((resolve) => setTimeout(resolve, ms))
  const until = async (test, ms = 40000) => {
    const end = Date.now() + ms
    while (Date.now() < end) {
      const found = await test()
      if (found) return found
      await sleep(250)
    }
    return null
  }

  const realFetch = window.__realFetch ?? window.fetch
  window.__realFetch = realFetch
  // Cloned from one real machine; an account without any (a fresh one) gets the smallest answer the OpenAPI document accepts.
  const empty = {
    ownership: "own",
    id: "",
    environment_id: "",
    alias: "",
    platform: "linux",
    architecture: "amd64",
    workspace_root: "",
    state: "online",
    seat_state: "active",
    public_identity_key: "",
    can_manage: true,
    can_maintain: true,
    shared: false,
    online: true,
    network_approved: true,
    permissions: [],
    installation_generation: 0,
    runtime_versions: {},
    capabilities: {
      file_receive: { configured: false, observed: false },
      tunnel_host: { configured: false, observed: false },
      terminal_host: { configured: false, observed: false },
      session_host: { configured: false, observed: false },
      keep_awake: { configured: false, observed: false },
      environment_injection: { configured: false, observed: false },
    },
    availability: {
      schema: null,
      desired_mode: "",
      desired_version: 0,
      observed_version: 0,
      status: "",
      update_rollbacks: 0,
      update_health: "",
    },
    runtime_diagnostics: {
      worker_generation: 0,
      worker_service_scope: "",
      connector_state: "",
      connector_generation: 0,
    },
    machine_capabilities: {
      schema: null,
      desired: { terminal: false, managed_ssh: false, file_receive: false, tunnel_manage: false },
      desired_version: 0,
      applied: { terminal: false, managed_ssh: false, file_receive: false, tunnel_manage: false },
      applied_version: 0,
      status: "",
    },
  }
  const sample = (await (await realFetch("/api/v1/machines?limit=1&workspace=personal")).json()).data.items[0] ?? empty
  const machines = Array.from({ length: 142 }, (_, i) => ({
    ...sample,
    id: `machine_stub_${i}`,
    alias: `stub-${i}`,
    state: i >= 130 ? "revoked" : i < 40 ? "online" : "offline",
    online: i < 40,
  }))
  window.fetch = async (input, init) => {
    const url = new URL(typeof input === "string" ? input : input.url, location.href)
    const live = machines.filter((m) => m.state !== "revoked")
    if (url.pathname === "/api/v1/machines/summary") {
      const online = live.filter((m) => m.online).length
      const by_state = { online, offline: live.length - online, pending: 0, revoked: machines.length - live.length }
      return Response.json({
        data: {
          total: live.length,
          by_state,
          by_platform: { linux: live.length, macos: 0, windows: 0, android: 0, app: 0 },
        },
      })
    }
    if (url.pathname !== "/api/v1/machines") return realFetch(input, init)
    // The cursor contract (PQ-04 C1): state and q filter on the server, total counts them.
    const state = url.searchParams.get("state")
    const q = (url.searchParams.get("q") ?? "").toLowerCase()
    const offset = Number(url.searchParams.get("cursor") ?? 0)
    const limit = Number(url.searchParams.get("limit") ?? 50)
    // None of the stubbed machines came from a recipe: source=recipe lists nothing, source=direct and no source list them all.
    const bySource = () => url.searchParams.get("source") !== "recipe"
    const chosen = (state ? machines.filter((m) => m.state === state) : live)
      .filter((m) => !q || m.alias.includes(q))
      .filter(bySource)
    const items = chosen.slice(offset, offset + limit)
    const next = offset + limit < chosen.length ? String(offset + limit) : undefined
    const pagination = { limit, offset, total: chosen.length, next_offset: next ? Number(next) : null }
    return Response.json({ data: { items, pagination, total: chosen.length, ...(next && { next_cursor: next }) } })
  }

  const rows = () => document.querySelectorAll("#machines-table tbody tr").length
  const range = () => document.querySelector("[data-list-range]")?.textContent.trim()
  const button = (label) =>
    [...document.querySelectorAll("#machines-table button")].find((b) => b.textContent.trim() === label)
  const page = () => new URL(location.href).searchParams.get("page")
  try {
    const first = await until(() => range()?.endsWith("of 130") && range())
    pass(
      "the stubbed 130 live machines are paged",
      first === "1–50 of 130" && rows() === 50,
      `${first ?? range() ?? "none"}, ${rows()} rows`,
    )
    const card = [...document.querySelectorAll("section > div")].find((c) => /^Machines/.test(c.innerText.trim()))
    // The card refreshes on its own one-minute interval, apart from the table.
    const read = () => card?.innerText.match(/(\d+)\s*Online[\s\S]*?(\d+)\s*Offline/)
    const numbers = (await until(() => read()?.[1] === "40" && read(), 75000)) ?? read()
    pass(
      "the card shows 40 online / 90 offline (revoked left out)",
      numbers?.[1] === "40" && numbers?.[2] === "90",
      numbers ? `${numbers[1]}/${numbers[2]}` : "none",
    )

    button("Next")?.click()
    await until(() => range()?.startsWith("51–"), 5000)
    button("Next")?.click()
    await until(() => range()?.startsWith("101–"), 5000)
    pass(
      "Next twice reaches page 3",
      range() === "101–130 of 130" && rows() === 30 && page() === "3",
      `${range()}, ${rows()} rows, ?page=${page()}`,
    )
    pass("Next is disabled on the last page", button("Next")?.disabled === true)
    button("Previous")?.click()
    await until(() => range()?.startsWith("51–"), 5000)
    pass("Previous goes back to page 2", range() === "51–100 of 130" && page() === "2", `${range()}, ?page=${page()}`)

    // A deep link: leave the page, then open /?page=3; the server's prefetch is real data, so wait
    // for the stubbed refresh.
    window.next.router.push("/config")
    await until(() => location.pathname === "/config", 10000)
    window.next.router.push("/?page=3")
    const deep = await until(() => range() === "101–130 of 130" && range())
    pass("?page=3 opens page 3", Boolean(deep), range() ?? "none")

    const type = (text) => {
      // Looked up per use: the server's page replaces the static shell's box after a navigation.
      const input = document.querySelector('#machines-table input[placeholder="Search machines"]')
      Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value").set.call(input, text)
      input.dispatchEvent(new Event("input", { bubbles: true }))
    }
    type("stub")
    await until(() => range()?.startsWith("1–"), 5000)
    pass("a new search starts at page 1", range() === "1–50 of 130", range() ?? "none")
    type("status:revoked")
    await until(() => !range() && rows() === 12, 20000)
    pass("Status → Revoked lists the 12 revoked, one page", !range() && rows() === 12, `${rows()} rows`)
    type("")
  } finally {
    window.fetch = realFetch
  }
  return steps
})()
