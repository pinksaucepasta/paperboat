// Search (⌘K, components/command-palette.tsx) in headless Chromium: one request per pause in typing, results of every
// type, actions, settings, recent items, keyboard only, and a phone. Signed in against scripts/flow-state-mock.mjs
// (see its header for how to start it and the console); the search answers themselves come from this file.
//   CONSOLE_ORIGIN=http://127.0.0.1:3101 PW_CHROMIUM=<chromium> [PW_MODULE=<playwright-core index.mjs>] node scripts/check-search.mjs
const { chromium } = await import(process.env.PW_MODULE ?? "playwright-core")
const origin = process.env.CONSOLE_ORIGIN
if (!origin) throw new Error("CONSOLE_ORIGIN is required")

let failed = 0
const pass = (step, ok, detail = "") => {
  if (!ok) failed++
  console.log(`${ok ? "PASS" : "FAIL"}  ${step}${!ok && detail ? `  (${detail})` : ""}`)
}

// ---- the server's side: everything named "flow…", a few of each type ---------------------------
const everything = {
  machine: [{ id: "m-alpha", name: "flow-alpha", address: "100.127.0.1", online: true }],
  terminal: [{ id: "t1", name: "flow-shell", detail: "flow-alpha", machine_id: "m-alpha" }],
  tunnel: [
    {
      id: "p1",
      name: "flow.temporary.example.test",
      detail: "127.0.0.1:3000",
      address: "https://flow.temporary.example.test",
    },
    ...Array.from({ length: 8 }, (_, i) => ({
      id: `tun${i}`,
      name: `flow-tunnel-${i}`,
      address: `https://flow-${i}.tunnel.example.test`,
    })),
  ],
  port_name: [{ id: "n1", name: "flow-port", detail: "Port 3000", address: "flow-port.local.example.test" }],
  domain: [{ id: "d1", name: "flow.example.test" }],
  recording: [{ id: "rec1", name: "flow-beta", detail: "terminal", at: new Date().toISOString() }],
  recipe: [{ id: "r1", name: "flow-recipe" }],
  api_token: [{ id: "k1", name: "flow-token" }],
}
let failing = []
function answer(url) {
  const q = (url.searchParams.get("q") ?? "").toLowerCase()
  const limit = Number(url.searchParams.get("limit") ?? 5)
  const types = url.searchParams.get("type")?.split(",") ?? Object.keys(everything)
  const groups = types.flatMap((type) => {
    const all = (everything[type] ?? []).filter((item) => Object.values(item).join(" ").toLowerCase().includes(q))
    return all.length ? [{ type, items: all.slice(0, limit), more: all.length > limit }] : []
  })
  return { data: { groups, failed: failing } }
}

const browser = await chromium.launch({ executablePath: process.env.PW_CHROMIUM ?? process.env.CHROME })
async function open(viewport, phone = false) {
  const context = await browser.newContext({
    viewport,
    hasTouch: phone,
    isMobile: phone,
    permissions: ["clipboard-read", "clipboard-write"],
  })
  const host = new URL(origin).hostname
  await context.addCookies([
    { name: "pb-dev-session", value: "search-check", domain: host, path: "/" },
    { name: "pb-workspace", value: "personal", domain: host, path: "/" },
  ])
  const page = await context.newPage()
  const requests = []
  await page.route("**/api/v1/search?*", (route) => {
    const url = new URL(route.request().url())
    requests.push(url)
    return route.fulfill({ json: answer(url) })
  })
  await page.goto(`${origin}/recipes`, { waitUntil: "load" })
  await page.getByRole("button", { name: "Search", exact: true }).waitFor()
  await page.waitForLoadState("networkidle").catch(() => {})
  return { context, page, requests }
}
const input = (page) => page.locator("[data-slot=command-input]")
/** The box, ready to type in: the window takes a moment to put the cursor there. */
const openSearch = async (page) => {
  // Ctrl K does nothing until the header has hydrated: the key's name (Ctrl K) is rendered only then.
  await page.waitForFunction(
    () =>
      /Mac|iPhone|iPad/.test(navigator.platform) ||
      [...document.querySelectorAll('button[aria-label="Search"] kbd')].some((key) => key.textContent === "Ctrl K"),
  )
  await page.keyboard.press("Control+k")
  await input(page).and(page.locator(":focus")).waitFor()
}
const option = (page, name) => page.getByRole("option", { name })
const group = (page, name) => page.locator("[cmdk-group-heading]", { hasText: new RegExp(`^${name}$`) })
const settled = (page) => page.locator("[data-slot=command-list]:not([data-searching])").waitFor()
const shows = (locator) =>
  locator
    .first()
    .waitFor({ timeout: 5000 })
    .then(
      () => true,
      () => false,
    )

// ---- a computer, keyboard only -----------------------------------------------------------------
{
  const { context, page, requests } = await open({ width: 1440, height: 900 })
  await openSearch(page)
  pass(
    "Ctrl+K opens search with the cursor in the box",
    await input(page).evaluate((el) => el === document.activeElement),
  )
  pass(
    "the empty box offers the actions",
    (await shows(option(page, /^New tunnel/))) && (await shows(option(page, /^Sign out/))),
  )
  await page.waitForTimeout(500)
  pass("opening asks the server for nothing", requests.length === 0, `${requests.length} requests`)

  await page.keyboard.type("flow", { delay: 50 })
  await shows(group(page, "Tunnels"))
  await settled(page)
  pass("typing sends one request, once it pauses", requests.length === 1, requests.map(String).join(" "))
  pass(
    "it names the workspace and the text",
    requests[0]?.searchParams.get("workspace") === "personal" && requests[0].searchParams.get("q") === "flow",
  )
  for (const title of [
    "Machines",
    "Terminals",
    "Tunnels",
    "Services",
    "Domains",
    "Recordings",
    "Recipes",
    "API tokens",
  ])
    pass(`results: ${title}`, await shows(group(page, title)))
  await option(page, /^More tunnels/).click()
  pass("More shows the rest of one type", await shows(option(page, /^flow-tunnel-7/)))
  pass(
    "and asks for that type alone",
    requests.at(-1).searchParams.get("type") === "tunnel" && requests.at(-1).searchParams.get("limit") === "50",
  )

  await input(page).fill("flow-recipe")
  await settled(page)
  await page.keyboard.press("Enter")
  pass(
    "Enter opens the highlighted result",
    await page.waitForURL(`${origin}/recipes/flow-recipe`, { timeout: 8000 }).then(
      () => true,
      () => false,
    ),
    page.url(),
  )
  await page.getByText("Revision", { exact: true }).filter({ visible: true }).first().waitFor()

  await openSearch(page)
  pass(
    "the recipe just opened leads the empty box",
    (await shows(group(page, "Recent"))) && /flow-recipe/.test(await page.getByRole("option").first().innerText()),
  )
  await page.keyboard.type("hide my email")
  await shows(option(page, /^Privacy/))
  await page.keyboard.press("Enter")
  pass(
    "a setting opens at its section",
    await page.waitForURL(`${origin}/account#privacy`, { timeout: 8000 }).then(
      () => true,
      () => false,
    ),
    page.url(),
  )

  for (const typed of ["AI agents", "MCP", "Claude", "Codex"]) {
    await openSearch(page)
    await page.keyboard.type(typed)
    pass(`“${typed}” finds AI agents`, await shows(option(page, /^AI agents/)))
    await page.keyboard.press("Escape")
  }

  await openSearch(page)
  await page.keyboard.type("tunnels")
  await shows(option(page, /^Tunnels$/))
  await option(page, /^Tunnels$/).click()
  pass(
    "“tunnels” opens the list of them",
    await page.waitForURL(`${origin}/tunnels`, { timeout: 8000 }).then(
      () => true,
      () => false,
    ),
    page.url(),
  )

  await openSearch(page)
  await page.keyboard.type("open a term")
  await page.keyboard.press("Enter")
  pass(
    "Open a terminal asks for the machine",
    (await input(page).getAttribute("placeholder")) === "New terminal on…" && (await shows(option(page, /^flow-beta/))),
  )
  await page.keyboard.press("Backspace")
  pass(
    "Backspace goes back to everything",
    (await input(page).getAttribute("placeholder")) === "Search or run a command",
  )
  await page.keyboard.type("copy")
  await page.keyboard.press("Enter")
  await shows(option(page, /^flow\.temporary/))
  await page.keyboard.type("flow.temp")
  await settled(page)
  await page.keyboard.press("Enter")
  pass(
    "Copy an address copies it",
    (await page.evaluate(() => navigator.clipboard.readText())) === "https://flow.temporary.example.test",
  )

  for (const [text, title] of [
    ["new tunnel", /tunnel/i],
    ["add machine", /Add a machine/],
    ["send files", /send/i],
  ]) {
    await openSearch(page)
    await page.keyboard.type(text)
    await page.keyboard.press("Enter")
    pass(
      `“${text}” opens its window here`,
      await shows(
        page.getByRole("dialog").filter({ hasText: title, hasNot: page.locator("[data-slot=command-input-wrapper]") }),
      ),
    )
    await page.keyboard.press("Escape")
    await page
      .getByRole("dialog")
      .first()
      .waitFor({ state: "hidden" })
      .catch(() => {})
  }

  failing = ["domain"]
  await openSearch(page)
  await page.keyboard.type("flow-t")
  pass(
    "a type that could not be searched is said, the rest still show",
    (await shows(option(page, /^Couldn’t search domains/))) && (await shows(option(page, /^flow-token/))),
  )
  failing = []
  await page.route(
    "**/api/v1/search?*",
    (route) => route.fulfill({ status: 500, json: { error: { code: "internal", message: "stub" } } }),
    { times: 5 },
  )
  await input(page).fill("network")
  pass(
    "a search that failed says so beside the pages it found",
    (await shows(option(page, /^Couldn’t search\. Try again/))) && (await shows(option(page, /^Network/))),
  )
  await page.unroute("**/api/v1/search?*").catch(() => {})
  await page.route("**/api/v1/search?*", (route) => route.fulfill({ json: answer(new URL(route.request().url())) }))
  await input(page).fill("nothing-has-this-name")
  await settled(page)
  pass("no match says so", await shows(page.getByText("Nothing found")))
  await page.keyboard.press("Escape")
  pass(
    "Escape closes",
    await input(page)
      .waitFor({ state: "hidden" })
      .then(
        () => true,
        () => false,
      ),
  )
  await context.close()
}

// ---- a phone -----------------------------------------------------------------------------------
{
  const { context, page } = await open({ width: 390, height: 844 }, true)
  await page.getByRole("button", { name: "Search", exact: true }).tap()
  await input(page).fill("flow")
  await shows(group(page, "Machines"))
  const box = await page.getByRole("dialog").boundingBox()
  pass(
    "phone: the window fits the screen",
    box.x >= 0 && box.x + box.width <= 390 && box.y + box.height <= 844,
    JSON.stringify(box),
  )
  const row = await option(page, /^flow-alpha/)
    .first()
    .boundingBox()
  pass("phone: rows are finger-sized", row.height >= 44, `${row.height}px`)
  pass(
    "phone: typing does not zoom the page",
    (await input(page).evaluate((el) => parseFloat(getComputedStyle(el).fontSize))) >= 16,
  )
  await context.close()
}

await browser.close()
process.exit(failed ? 1 : 0)
