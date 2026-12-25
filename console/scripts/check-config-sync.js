// Browser check for F11-05 (console Config sync screens). READ ONLY: paste into the console of a
// signed-in tab on /config (the workspace whose machines have config sync). Compares the all-machines
// table with `GET /v1/config-sync/status` (machine, repository, direction, files, status wording,
// last synced, chosen by) and each repository's "Used by N machines", then opens the machine page of
// the most interesting row (conflicts first, then waiting for approval, then the first) and compares
// its details and its Conflicts / Waiting for approval / Skipped lists with the server. It clicks only table links and Refresh; it never
// resolves, approves, pulls or pushes anything (those are `pb config` commands on the machine).
// Prints the steps (window.__checkSteps).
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
      await sleep(300)
    }
    return null
  }
  const get = async (path) => {
    for (let attempt = 0; ; attempt++) {
      try {
        return (await (await fetch(`/api/v1/${path}`, { signal: AbortSignal.timeout(8000) })).json()).data
      } catch (error) {
        if (attempt >= 4) throw error
        await sleep(600)
      }
    }
  }
  const main = () => document.querySelector("main main") ?? document.querySelector("main")
  const direction = {
    bidirectional: "Two-way",
    pull_only: "From the repository",
    push_only: "To the repository",
    disabled: "Off",
  }
  const chosenBy = { machine: "This machine", tag_rule: "Policy rule", recipe: "Recipe", team: "Team" }
  // The wording the console promises for a state; the server's raw state decides which one applies.
  const expectedStatus = (e) => {
    const conflicts = e.conflicts?.length ?? 0
    if (conflicts) return `${conflicts} ${conflicts === 1 ? "conflict" : "conflicts"}`
    if (e.review?.length) return "Waiting for approval"
    return (
      {
        healthy: "In sync",
        watching: "In sync",
        syncing: "Syncing",
        restoring: "Syncing",
        pending: "Syncing",
        offline: "Offline",
        disabled: "Off",
        consent_required: "Needs consent on the machine",
        revoked: "Access revoked",
        warning: "Warning",
        sync_uncertain: "Couldn’t confirm the last sync",
      }[e.state] ?? null
    )
  }

  // GitHub is only the account link; repositories (and "+ Connect") are their own section; team repositories show
  // to a team's owners and admins only.
  const workspaces = await get("workspaces")
  const team = document.cookie.match(/pb-workspace=([a-z0-9-]+)/)?.[1] ?? "personal"
  const current = (workspaces?.items ?? []).find((w) => w.id === team)
  const isPersonal = current?.kind !== "team"
  // A team's owners and admins connect its repositories with their own GitHub accounts, so they see them too.
  const teamAdmin = !isPersonal && ["owner", "admin"].includes(current?.role)
  const pageText = main()?.innerText ?? ""
  if (isPersonal) {
    pass("GitHub block names the accounts, not a repository", !/config in /.test(pageText))
    pass("Repositories section has a Connect button", /Repositories/.test(pageText) && /Connect/.test(pageText))
    pass("a Personal workspace shows no team repositories", !/Team repositories/.test(pageText))
  } else {
    pass("team repositories show to a team's owners and admins only", /Team repositories/.test(pageText) === teamAdmin)
    pass("the GitHub accounts show to a team's owners and admins only", /GitHub accounts/.test(pageText) === teamAdmin)
  }
  // Each repository says how many machines use it; your own list is shown only in the Personal workspace.
  const repositories = isPersonal ? ((await get("config-repositories?workspace=personal&limit=20"))?.items ?? []) : []
  for (const repository of repositories) {
    const count = repository.machine_count ?? 0
    const used = count === 0 ? "Not used" : `Used by ${count} ${count === 1 ? "machine" : "machines"}`
    pass(
      `repository ${repository.display_name} says "${used}"`,
      Boolean(await until(() => (main()?.innerText ?? "").includes(used))),
    )
  }

  // The table lists the machines that sync; the ones that don't are folded under "Not syncing".
  const status = await get("config-sync/status?limit=200&state=configured")
  const idle = await get("config-sync/status?limit=1&state=disabled")
  const environments = status?.environments ?? []
  const idleTotal = idle?.pagination?.total ?? 0
  pass("the server reports config sync", Boolean(status), `${environments.length} sync, ${idleTotal} don't`)
  if (idleTotal)
    pass(
      "machines that don't sync are folded under Not syncing",
      (await until(() => main()?.innerText.includes(`Not syncing · ${idleTotal}`))) !== null,
    )
  if (!environments.length) {
    pass("the page says config sync is not set up", /not set up|Set up|No machine/i.test(main()?.innerText ?? ""))
    return steps
  }
  const table = await until(() => main()?.querySelector("table"))
  pass("the page lists the machines in a table", Boolean(table))
  if (!table) return steps
  const rows = [...table.querySelectorAll("tbody tr")]
  pass("one row per machine", rows.length === environments.length, `${rows.length} of ${environments.length}`)
  for (const environment of environments) {
    const row = rows.find((r) => r.querySelector("td a")?.textContent.trim() === environment.alias)
    const cells = row ? [...row.querySelectorAll("td")].map((c) => c.innerText.trim()) : []
    const wanted = expectedStatus(environment)
    const ok =
      Boolean(row) &&
      cells[1] === (environment.repository_name ?? "") &&
      cells[2] === (direction[environment.mode ?? ""] ?? "") &&
      cells[3] === (chosenBy[environment.source ?? ""] ?? "") &&
      cells[4] === (environment.repository_name ? String(environment.managed_path_count) : "") &&
      (wanted ? cells[5] === wanted || row.querySelector(`[aria-label="${wanted}"]`) !== null : cells[5].length > 0) &&
      (environment.last_successful_sync_at
        ? cells[6].length > 0 && cells[6] !== "Never"
        : cells[6] === (environment.repository_name ? "Never" : ""))
    pass(
      `row for ${environment.alias} matches the server`,
      ok,
      ok ? `${cells[3]} · ${cells[5]}` : JSON.stringify(cells),
    )
  }

  const conflicted = environments.find((e) => e.conflicts?.length)
  if (conflicted) {
    const row = rows.find((r) => r.querySelector("td a")?.textContent.trim() === conflicted.alias)
    const dot = row?.querySelector("td span[aria-hidden].rounded-full")
    pass(
      "a conflict's dot has the warning colour",
      Boolean(dot?.classList.contains("bg-warning")),
      dot?.className ?? "no dot",
    )
  }

  // Refresh re-reads the server without changing anything.
  const refresh = [...document.querySelectorAll("button")].find((b) => b.textContent.trim() === "Refresh")
  if (refresh) {
    refresh.click()
    pass("Refresh is available and the page stays", Boolean(await until(() => main()?.querySelector("table"))))
  }

  // Open the most interesting machine.
  const pick =
    environments.find((e) => e.conflicts?.length) ??
    environments.find((e) => e.review?.length) ??
    environments.find((e) => e.state !== "disabled") ??
    environments[0]
  const link = rows.find((r) => r.querySelector("td a")?.textContent.trim() === pick.alias)?.querySelector("td a")
  link?.click()
  // A machine page keeps its tabs in the inner main, so read the outer one.
  const page = () => document.querySelector("main")
  const opened = await until(() => page()?.innerText.includes("Details") && page().innerText.includes("Files synced"))
  pass(`the machine page for ${pick.alias} opens`, Boolean(opened))
  if (!opened) return steps
  const text = page().innerText
  const detail = (label) => {
    const index = text.indexOf(label)
    return index < 0
      ? ""
      : text
          .slice(index + label.length)
          .split("\n")
          .filter(Boolean)[0]
          ?.trim()
  }
  pass("details show the repository", pick.repository_name ? detail("Repository") === pick.repository_name : true)
  // A machine that doesn't sync has no direction; the details show a dash for it.
  pass("details show the direction", detail("Direction") === (direction[pick.mode ?? ""] ?? "—"))
  pass("details show who chose the repository", detail("Chosen by") === (chosenBy[pick.source ?? ""] ?? "—"))
  pass("details show the file count", detail("Files synced") === String(pick.managed_path_count))
  pass(
    "details show how updates apply",
    detail("Updates") === (pick.automatic_updates ? "Automatic" : "After approval"),
  )
  for (const [title, paths] of [
    ["Conflicts", pick.conflicts ?? []],
    ["Waiting for approval", pick.review ?? []],
    ["Skipped", pick.skipped ?? []],
  ]) {
    const listed = paths.length
      ? paths.every((p) => text.includes(p.path)) && text.includes(title)
      : !text.includes(`\n${title}\n`)
    pass(`${title} list matches the server`, listed, `${paths.length} paths`)
  }
  pass("the page points to pb config on the machine, not buttons here", !/Resolve|Force pull|Force push/.test(text))
  return steps
})()
