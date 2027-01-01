// Scripted browser check of the panel against scripts/fixture.mts (no real server, no database). It runs the BUILT app
// (`bun run build` first), signs in, opens every page, and takes the actions that matter, checking what the server got.
// The fixture refuses what the server's own guard refuses: a role without the right, a wrong target, a missing reason.
//
// usage: PW_MODULE=<playwright-core index.mjs> PW_CHROMIUM=<chromium path> node scripts/check-admin.mjs
// With APP_URL it drives a panel that runs already (its server and status service at FIXTURE_PORT).
import { spawn } from "node:child_process"
import { limit, measure } from "../../console/scripts/text-centering.mjs"
import { selfhostReads } from "./selfhost-fixture.mjs"
import { emergencyRun, portRules, reference, selfhostServer, startFixture } from "./fixture.mts"

const { chromium } = await import(process.env.PW_MODULE ?? "playwright-core")
const APP_PORT = Number(process.env.APP_PORT ?? 3199)
const FIXTURE_PORT = Number(process.env.FIXTURE_PORT ?? 3198)
const ORIGIN = process.env.APP_URL ?? `http://127.0.0.1:${APP_PORT}`
const REASON = "Third report this week"

const fixture = await startFixture(FIXTURE_PORT)
const app = process.env.APP_URL
  ? undefined
  : spawn("node", ["node_modules/next/dist/bin/next", "start", "-p", String(APP_PORT), "-H", "127.0.0.1"], {
      env: {
        ...process.env,
        ADMIN_ORIGIN: ORIGIN,
        ADMIN_PAPERBOAT_SERVER_URL: `http://127.0.0.1:${FIXTURE_PORT}`,
        STATUS_API_URL: `http://127.0.0.1:${FIXTURE_PORT}`,
        STATUS_ADMIN_TOKEN: "fixture",
        NEXT_TELEMETRY_DISABLED: "1",
      },
      stdio: ["ignore", "inherit", "inherit"],
    })

const results = []
const noise = []
let browser, p
async function step(name, run) {
  try {
    await run()
    results.push([true, name])
  } catch (error) {
    results.push([
      false,
      `${name}  (${String(error.message ?? error)
        .split("\n")
        .slice(0, 4)
        .join(" ")
        .replaceAll(/\u001b\[\d+m/g, "")})`,
    ])
    // The next step starts from a clean page, not from this one's open dialog.
    await p.goto(`${ORIGIN}/users`).catch(() => {})
  }
}
const expect = (ok, what) => {
  if (!ok) throw new Error(what)
}

/** A page signed in as a session of the fixture. */
async function signedIn(session) {
  const context = await browser.newContext({ viewport: { width: 1440, height: 1000 } })
  context.setDefaultTimeout(8000)
  if (session)
    await context.addCookies([
      { name: "pb-operator-session", value: session, url: ORIGIN },
      { name: "pb-admin-csrf", value: "csrf-fixture", url: ORIGIN },
    ])
  const page = await context.newPage()
  page.on("pageerror", (e) => noise.push(`${page.url()}: ${e.message.slice(0, 200)}`))
  page.on("request", (r) => {
    if (
      new URL(r.url()).origin !== new URL(ORIGIN).origin &&
      !r.url().startsWith("data:") &&
      !r.url().startsWith("blob:") &&
      // A download comes from the file storage.
      new URL(r.url()).pathname !== "/files/bundle.zip" &&
      // Making the GitHub App sends the browser there.
      !r.url().startsWith("https://github.example.test/settings/apps/new")
    )
      noise.push(`asked ${new URL(r.url()).origin}`)
  })
  return page
}

/** What PAPERBOAT_SELF_HOSTED=true makes of this script: the page of a self-hosted server. */
const selfHost = (page) =>
  page.route("**/runtime-config.js", (route) =>
    route.fulfill({
      contentType: "text/javascript",
      body: "window.__PB_CONFIG__={selfHosted:true};document.documentElement.dataset.selfHosted=''",
    }),
  )

const open = async (path) => {
  await p.goto(ORIGIN + path)
  await p.locator("main main").waitFor()
  await ready()
}
/** Pictures of the window, dark and light, when SHOTS names a folder. */
const shot = async (name) => {
  if (!process.env.SHOTS) return
  const size = p.viewportSize()
  for (const [suffix, view] of [
    ["", size],
    ["-390", { width: 390, height: 844 }],
  ]) {
    await p.setViewportSize(view)
    for (const colorScheme of ["dark", "light"]) {
      await p.emulateMedia({ colorScheme })
      await p.waitForTimeout(400)
      await p.screenshot({ path: `${process.env.SHOTS}/${name}${suffix}-${colorScheme}.png` })
    }
  }
  await p.setViewportSize(size)
}
/** Pictures at 1280 and 360 px, dark and light, when SHOTS names a folder. */
const shotPair = async (name) => {
  if (!process.env.SHOTS) return
  const size = p.viewportSize()
  for (const [suffix, view] of [
    ["1280", { width: 1280, height: 800 }],
    ["360", { width: 360, height: 780 }],
  ]) {
    await p.setViewportSize(view)
    for (const colorScheme of ["dark", "light"]) {
      await p.emulateMedia({ colorScheme })
      await p.waitForTimeout(300)
      await p.screenshot({ path: `${process.env.SHOTS}/${name}-${suffix}-${colorScheme}.png` })
    }
  }
  await p.setViewportSize(size)
}
const ready = () =>
  p.waitForFunction(() => !document.querySelector('[data-state="loading"], main [data-slot="skeleton"]'))
const main = () => p.locator("main main")
const has = (text) => main().getByText(text).first().waitFor()
const dialog = () => p.getByRole("dialog").last()
const row = (text) => main().locator("tbody tr").filter({ hasText: text }).first()
const rows = () => main().locator("tbody tr").count()
const button = (name, scope = main()) => scope.getByRole("button", { name, exact: true }).first().click()
// Ctrl K does nothing until the header has hydrated: the key's name (Ctrl K) is rendered only then.
const searchKey = async () => {
  await p.waitForFunction(
    () =>
      /Mac|iPhone|iPad/.test(navigator.platform) ||
      [...document.querySelectorAll('button[aria-label="Search"] kbd')].some((key) => key.textContent === "Ctrl K"),
  )
  await p.keyboard.press("Control+k")
}
const choose = async (label, option) => {
  await dialog()
    .getByRole("button", { name: new RegExp(`^${label}: `) })
    .click()
  await p.getByRole("menuitemradio", { name: option }).first().click()
}
/** Opens the "…" of a row and picks an entry. */
const inMenu = async (text, entry) => {
  await row(text).getByRole("button", { name: "Actions" }).click()
  await p.getByRole("menuitem", { name: entry }).click()
}
/** Fills in what a confirmation asks, sends it, and returns what the server got; every write must name its target. */
async function confirm(submit, { reason, note, name, fields = {} } = {}) {
  const before = fixture.writes.length
  const send = dialog().getByRole("button", { name: submit, exact: true })
  for (const [label, value] of Object.entries(fields)) await dialog().getByLabel(label).fill(value)
  if (name) expect(await send.isDisabled(), `${submit} works before the name is typed`)
  if (reason)
    await dialog()
      .getByLabel(/^Reason/)
      .fill(reason)
  if (note)
    await dialog()
      .getByLabel(/^Internal note/)
      .fill(note)
  if (name) await dialog().getByLabel(/^Type/).fill(name)
  await send.click()
  await p.waitForFunction(() => !document.querySelector("[data-action-dialog][aria-busy=true]"))
  const error = await dialog()
    .locator("[data-action-error]")
    .textContent({ timeout: 200 })
    .catch(() => "")
  expect(!error, `refused: ${error}`)
  const sent = fixture.writes.slice(before)
  expect(sent.length > 0, "nothing was sent")
  if (reason)
    expect(
      sent.every((w) => w.reason === reason),
      "the reason was not sent",
    )
  return sent
}
const gone = () => p.waitForFunction(() => !document.querySelector('[role="dialog"]'))

try {
  for (let i = 0; ; i++) {
    if (
      await fetch(`${ORIGIN}/login`).then(
        (r) => r.ok,
        () => false,
      )
    )
      break
    if (i > 60) throw new Error("the panel did not start")
    await new Promise((r) => setTimeout(r, 500))
  }
  browser = await chromium.launch({ executablePath: process.env.PW_CHROMIUM })

  // ---- sign-in
  p = await signedIn()
  await step(
    "a page asks for sign-in and is opened afterwards; a wrong password says so, without a reference: it is no fault of ours",
    async () => {
      const asked = []
      p.on("request", (r) => r.url().includes("/api/v1/auth/") && asked.push(r.url()))
      await p.goto(`${ORIGIN}/teams`)
      await p.waitForURL(/\/login/)
      await p.getByLabel("Email").fill("root@example.test")
      await p.getByLabel("Password").fill("wrong")
      await p.getByRole("button", { name: "Sign in", exact: true }).click()
      const said = await p.locator("main").getByRole("alert").textContent()
      expect(said.startsWith("The address or the password is wrong.") && !said.includes("support_"), `said ${said}`)
      expect(
        asked.length === 0 && (await p.getByRole("button", { name: /Forgot password|Continue with/ }).count()) === 0,
        "our own cloud's panel offers a provider or a forgotten password",
      )
      await p.getByLabel("Password").fill("correct horse battery")
      await p.getByRole("button", { name: "Sign in", exact: true }).click()
      await p.getByLabel("6-digit code").waitFor()
      await p.getByRole("button", { name: "Start again" }).click()
      await p.getByLabel("Email").fill("root@example.test")
      await p.getByLabel("Password").fill("correct horse battery")
      await p.getByRole("button", { name: "Sign in", exact: true }).click()
      await p.getByLabel("6-digit code").fill("123456") // the sixth digit sends it
      await p.waitForURL(`${ORIGIN}/teams`)
      await has("Northwind Robotics")
      expect(
        !(await p.evaluate(() => document.cookie)).includes("pb-operator-session"),
        "the page can read the session",
      )
    },
  )
  await step(
    "an invitation link leaves the address bar, sets the password and the authenticator, and shows the recovery codes once",
    async () => {
      p = await signedIn()
      await p.goto(`${ORIGIN}/login#invite=invite-FIXTURE-token&email=new%40example.test`)
      await p.getByText("Welcome").waitFor()
      expect(!p.url().includes("invite"), "the invitation stays in the address bar")
      expect((await p.getByLabel("Email").inputValue()) === "new@example.test", "the email is not filled in")
      await p.getByLabel("Your name").fill("Nadia Brandt")
      await p.getByLabel("Choose a password").fill("a sufficiently long password")
      await p.getByRole("button", { name: "Set password and continue" }).click()
      for (const width of [360, 1440]) {
        await p.setViewportSize({ width, height: 1000 })
        expect(
          await p.locator("[data-mfa-enroll] button span").evaluate((el) => el.scrollWidth <= el.clientWidth),
          `the authenticator's key is cut at ${width}`,
        )
        await p.getByLabel("6-digit code").fill("12345")
        const boxes = await p.locator("[data-slot=input-otp-slot]").evaluateAll((slots) =>
          slots.map((slot) => {
            const box = slot.getBoundingClientRect()
            const text = document.createRange()
            text.selectNodeContents(slot)
            const digit = (slot.querySelector(".animate-caret-blink") ?? text).getBoundingClientRect() // the empty one holds the caret
            const first = slots[0].getBoundingClientRect()
            return {
              same: Math.abs(box.top - first.top) + Math.abs(box.width - first.width),
              square: Math.abs(box.width - box.height),
              across: Math.abs(digit.left + digit.right - box.left - box.right) / 2,
              down: Math.abs(digit.top + digit.bottom - box.top - box.bottom) / 2,
            }
          }),
        )
        expect(
          boxes.length === 6 && boxes.every((b) => b.same < 0.1 && b.square < 0.1 && b.across <= 1 && b.down <= 1),
          `the code's boxes at ${width}: ${JSON.stringify(boxes)}`,
        )
      }
      await p.getByLabel("6-digit code").fill("123456")
      await p.locator("[data-recovery-codes]").waitFor()
      await p.getByRole("button", { name: "I saved them" }).click()
      await p.waitForURL(/\/overview/)
    },
  )

  const named = (name) => p.getByRole("button", { name, exact: true })
  const visitor = async () => {
    fixture.failing.clear()
    fixture.pending.clear()
    p = await signedIn()
  }
  const invitedWith = async (token) => {
    await p.goto(`${ORIGIN}/login#invite=${token}&email=new%40example.test`)
    await p.getByLabel("Your name").fill("Nadia Brandt")
    await p.getByLabel("Choose a password").fill("a sufficiently long password")
    await named("Set password and continue").click()
  }
  await step("a server that does not answer is not a sign-in page", async () => {
    await visitor()
    fixture.failing.add("/v1/operator/me")
    await p.goto(`${ORIGIN}/login`)
    await p.locator("[data-error-block]").waitFor()
    expect((await p.getByLabel("Password").count()) === 0, "a sign-in page although the server does not answer")
    fixture.failing.clear()
    await named("Retry").click()
    await p.getByLabel("Password").waitFor()
  })
  await step("a used invitation leads back to the sign-in, with its address", async () => {
    await visitor()
    await invitedWith("used")
    await named("Back to sign-in").click()
    await p.getByLabel("Password", { exact: true }).waitFor()
    expect((await p.getByLabel("Email").inputValue()) === "new@example.test", "the address is gone")
  })
  await step("without the authenticator's key there is no code to type, but another try", async () => {
    await visitor()
    fixture.failing.add("/v1/operator/mfa/enroll")
    await invitedWith("invite-FIXTURE-token")
    await named("Start again").waitFor()
    expect((await p.getByLabel("6-digit code").count()) === 0, "a code field without a key")
    fixture.failing.clear()
    await named("Retry").click()
    await p.getByAltText("Code for your authenticator app").waitFor()
  })
  await step("starting again that fails says so, stays, and keeps what the next try needs", async () => {
    await visitor()
    await p.goto(`${ORIGIN}/login`)
    await p.getByLabel("Email").fill("root@example.test")
    await p.getByLabel("Password").fill("correct horse battery")
    await named("Sign in").click()
    await p.getByLabel("6-digit code").waitFor()
    fixture.failing.add("/v1/operator/logout")
    await named("Start again").click()
    await p.getByText("Couldn’t start again").waitFor()
    expect(
      (await p.context().cookies()).some((c) => c.name === "pb-admin-csrf" && c.value),
      "the session lost its CSRF token",
    )
    fixture.failing.clear()
    await named("Start again").click()
    await p.getByLabel("Password").waitFor()
  })
  fixture.failing.clear()
  fixture.pending.clear()

  await step(
    "the sign-in card: the other theme's on our own cloud, the page's own on a self-hosted server",
    async () => {
      p = await signedIn()
      const looks = {}
      for (const selfHosted of [false, true]) {
        if (selfHosted) await selfHost(p)
        for (const colorScheme of ["dark", "light"]) {
          await p.emulateMedia({ colorScheme })
          await p.goto(`${ORIGIN}/login`)
          await p.locator(".sign-in-card h1").waitFor()
          const [page, card, bar] = await p
            .locator(".sign-in-page, .sign-in-card, [data-slot=sign-in-bar]")
            .evaluateAll((all) =>
              all.map((el) => getComputedStyle(el)).map((s) => [s.backgroundColor, s.backgroundImage]),
            )
          looks[`${selfHosted ? "own" : "cloud"}-${colorScheme}`] = { page, card, bar }
        }
      }
      const { "cloud-dark": cd, "cloud-light": cl, "own-dark": od, "own-light": ol } = looks
      expect(
        cd.card[0] === ol.card[0] && cl.card[0] === od.card[0] && od.card[0] !== ol.card[0],
        `the card's colour ${JSON.stringify(looks)}`,
      )
      expect(
        [cd.bar, cl.bar, od.page, ol.page].every((s) => s[1].includes("gradient")) &&
          [cd.page, cl.page, od.bar, ol.bar].every((s) => s[1] === "none"),
        `where the brand's blue is ${JSON.stringify(looks)}`,
      )
    },
  )

  // ---- every page
  p = await signedIn("admin")
  await step("the first page is the Overview, and the menu opens every page", async () => {
    await p.goto(ORIGIN)
    await p.waitForURL(`${ORIGIN}/overview`)
    await p.getByRole("button", { name: "Notices and problems, 4 unread" }).click()
    await shotPair("bell")
    const size = p.viewportSize()
    await p.setViewportSize({ width: 360, height: 780 })
    await p.waitForTimeout(400)
    const panel = await p.locator('[data-slot="popover-content"]').boundingBox()
    const gaps = [panel.x, 360 - panel.x - panel.width]
    expect(
      gaps.every((gap) => Math.abs(gap - 8) <= 0.5),
      `the bell's gaps on a phone: ${gaps}`,
    )
    // One notice and one problem read: the notice stays, the problem leaves, and the number follows.
    const pop = p.locator('[data-slot="popover-content"]')
    await pop.getByRole("button", { name: "Mark as read" }).first().click()
    await pop.getByRole("button", { name: "Mark as read" }).first().click()
    await p.getByRole("button", { name: "Notices and problems, 2 unread" }).waitFor()
    expect((await pop.locator("[data-notice-read=true]").count()) === 1, "the read notice left the bell")
    await pop.getByRole("button", { name: "Mark all as read" }).click()
    await p.getByRole("button", { name: "Notices and problems", exact: true }).waitFor()
    expect((await pop.locator("[data-notice-read=false]").count()) === 0, "something stayed unread")
    fixture.world("admin").bell.read = []
    await p.keyboard.press("Escape")
    await p.setViewportSize(size)
    // The menu is a closed sheet on a phone; it stands beside the page again a frame after the window is wide.
    await p.locator('[data-sidebar] a[href="/settings"]').first().waitFor()
    const titles = await p
      .locator("nav a, [data-sidebar] a")
      .evaluateAll((links) => [...new Set(links.map((a) => new URL(a.href).pathname))].filter((path) => path !== "/"))
    const wanted = [
      "overview",
      "errors",
      "users",
      "teams",
      "machines",
      "abuse",
      "regions",
      "servers",
      "releases",
      "announcements",
      "analytics",
      "audit",
      "settings",
    ].map((x) => `/${x}`)
    expect(
      wanted.every((x) => titles.includes(x)),
      `the menu has ${titles}`,
    )
    for (const path of wanted) {
      await p.locator(`a[href="${path}"]`).first().click()
      await p.waitForURL(ORIGIN + path)
      await ready()
      expect((await p.locator("[data-error-block]").count()) === 0, `${path} shows an error`)
    }
  })
  await step("Overview: the parts of the service, and numbers that open their lists", async () => {
    await open("/overview")
    await p.getByRole("button", { name: "Notices and problems, 4 unread" }).waitFor()
    expect((await main().locator("[data-open-problems]").count()) === 0, "overview still has a Problems section")
    await main().locator("[data-regions] li").filter({ hasText: "Europe" }).getByText("1 of 3 not answering").waitFor()
    for (const [figure, value, path] of [
      ["Users", "120", "/users"],
      ["Machines", "120", "/machines"],
      ["Current release", "2026.12.20.1", "/releases"],
      ["Failed payments", "", "/users?state=unpaid"],
    ]) {
      await open("/overview")
      const item = main().locator("[data-figures] li").filter({ hasText: figure })
      if (value) await item.getByText(value, { exact: true }).waitFor()
      await item.getByRole("link", { name: figure }).click()
      await p.waitForURL(ORIGIN + path)
    }
    await ready()
    await row("jonas.lindqvist@studio.example.net").getByText("Payment failed").waitFor()
  })
  await step(
    "Errors: a pasted reference opens its error, a request lists what it hit, and the tracker’s issues are there",
    async () => {
      await open("/errors")
      const all = await rows()
      expect(all === 4, `expected 4 grouped errors, got ${all}`)
      await row("Machine unreachable").getByText("2 people").waitFor()
      await row("Machine unreachable").getByText("23", { exact: true }).waitFor()
      for (const path of ["/errors", `/errors/${reference("err")}`]) {
        await open(path)
        await p.setViewportSize({ width: 360, height: 844 })
        const tall = await p.evaluate(() =>
          [...document.querySelectorAll("main main tbody tr")]
            .filter((tr) => tr.getBoundingClientRect().height > 64)
            .map((tr) => tr.textContent?.slice(0, 60)),
        )
        expect(tall.length === 0, `${path}: row wrapped at 360px: ${JSON.stringify(tall)}`)
        await p.setViewportSize({ width: 1440, height: 1000 })
      }
      await open("/errors")
      const field = main().getByPlaceholder(/Paste a reference/)
      const request = `request_${reference("req0").slice(8)}`
      await field.fill(request)
      await p.waitForURL(/q=request_/)
      await p.waitForFunction((n) => {
        const rows = document.querySelectorAll("main main tbody tr").length
        return rows > 0 && rows < n
      }, all)
      await field.fill("not one")
      await has("Not a reference.")
      await field.fill(`It said ${reference("err")}.`)
      await p.waitForURL(`${ORIGIN}/errors/${reference("err")}`)
      for (const said of ["net.OpError: i/o timeout", "2026.12.20.1", "Mira Okonkwo", "mira-macbook"]) await has(said)
      await button("Technical details")
      await has(request)
      const related = main().locator("section").filter({ hasText: "Related errors" })
      await related.locator("tbody tr").first().waitFor()
      await related.getByText(reference("err4")).waitFor()
      await related.getByText(reference("err8")).waitFor()
      await related.getByText("1–20 of 21").waitFor()
      await button("Next", related)
      await related.getByText("21–21 of 21").waitFor()
      await related.getByText(reference("rel17")).waitFor()
      await open(`/errors/${reference("bundle")}`)
      await has("184 kB")
      await has("Kept until")
      await has("Jonas Lindqvist")
      await shot("errors-bundle")
      const [file] = await Promise.all([p.waitForEvent("download"), button("Download")])
      expect(file.suggestedFilename() === "paperboat-bundle.zip", `downloaded ${file.suggestedFilename()}`)
      const link = `/v1/admin/support/${reference("bundle")}/bundle`
      fixture.failing.add(link)
      await button("Download")
      await has("This part is unavailable.")
      fixture.failing.delete(link)
      await open(`/errors/${reference("unfinished")}`)
      await has("has not finished")
      expect((await main().getByRole("button", { name: "Download" }).count()) === 0, "an unfinished upload downloads")
    },
  )
  await step("Errors: bug reports are listed, open their report, and download from the row’s menu", async () => {
    await open("/errors?tab=reports")
    expect((await rows()) === 3, `expected 3 bug reports, got ${await rows()}`)
    await row("The app on Jonas’s phone").getByText("369 kB").waitFor()
    await shotPair("admin-bug-reports")
    await p.setViewportSize({ width: 360, height: 844 })
    const tall = await p.evaluate(
      () => [...document.querySelectorAll("main main tbody tr")].filter((tr) => tr.offsetHeight > 64).length,
    )
    expect(tall === 0, "a bug report row wrapped at 360px")
    await p.setViewportSize({ width: 1440, height: 1000 })
    await row("mira-macbook").getByRole("button", { name: "Actions" }).click()
    const [file] = await Promise.all([
      p.waitForEvent("download"),
      p.getByRole("menuitem", { name: "Download" }).click(),
    ])
    expect(file.suggestedFilename() === "paperboat-bundle.zip", `downloaded ${file.suggestedFilename()}`)
    await row("mira-macbook")
      .getByRole("link", { name: /mira-macbook/ })
      .click()
    await p.waitForURL(`${ORIGIN}/errors/${reference("bundle")}`)
    await open("/users/usr_1000?tab=bug-reports")
    expect((await rows()) === 1, `expected the user’s 1 bug report, got ${await rows()}`)
  })
  await step(
    "Errors: a record shows what the tracker has, all failures open in the panel, a silent tracker hides nothing",
    async () => {
      await open(`/errors/${reference("err")}`)
      await has("gateway_terminal_relay.go:214")
      expect((await main().getByText("asm_amd64.s").count()) === 0, "the whole stack is open at first")
      await button("Show all 9")
      await has("asm_amd64.s:1700")
      await has("relay chosen")
      await has("Shown to")
      await open("/errors")
      await p.getByRole("tab", { name: "Slow requests" }).click()
      await has("GET /v1/machines")
      await has("9.2 s")
      await shot("errors-slow")
      await p.getByRole("tab", { name: "Logs" }).click()
      await has("draining edge connection")
      await has("Error of this request")
      await shot("errors-logs")
      await open("/errors?tab=logs&level=error&part=console")
      await has("console api failure")
      await p.getByRole("tab", { name: "All failures" }).click()
      await has("PAPERBOAT-SERVER-44")
      await button("internal_error: network_timeout")
      await p.waitForURL(`${ORIGIN}/errors/tracker/paperboat-server/9100`)
      await ready()
      await has("214 times")
      await has("gateway_terminal_relay.go:214")
      const link = main().locator("a").filter({ hasText: "Open in the error tracker" })
      expect((await link.getAttribute("href")) === "https://errors.example.test/org/issues/9100", "the tracker link")
      await main()
        .getByRole("link", { name: reference("err") })
        .click()
      await p.waitForURL(`${ORIGIN}/errors/${reference("err")}`)
      await open(`/errors/${reference("down")}`)
      await has("The error tracker isn’t answering.")
      await has("open terminal")
      await main().getByRole("button", { name: "Retry" }).waitFor()
    },
  )
  await step("a server someone runs themselves shows nothing that only ours has", async () => {
    const ours = p
    await step("a self-hosted server's panel offers its providers and a new password, and the way back", async () => {
      p = await signedIn("nobody-selfhost")
      await selfHost(p)
      await p.goto(`${ORIGIN}/login`)
      await p.getByRole("button", { name: "Continue with Pocket ID" }).waitFor()
      await p.getByLabel("Email").fill("root@example.test")
      await p.getByRole("button", { name: "Forgot password?" }).click()
      const asked = p.waitForRequest((r) => r.url().endsWith("/api/v1/auth/password/forgot"))
      await p.getByRole("button", { name: "Send link" }).click()
      expect((await asked).postDataJSON().email === "root@example.test", "the address was not sent")
      await p.getByText("If that address has an account, a link is on its way. It works for 20 minutes.").waitFor()
      await p.getByRole("button", { name: "Back to sign-in" }).click()
      await p.getByLabel("Password").waitFor()
    })
    p = await signedIn("admin-selfhost")
    try {
      await open("/overview")
      const problems = selfhostReads["/v1/admin/problems"].open.length
      await p.getByRole("button", { name: `Notices and problems, ${problems} unread`, exact: true }).waitFor()
      expect((await main().locator("[data-open-problems]").count()) === 0, "overview still has a Problems section")
      expect((await p.getByRole("tab", { name: "Status page" }).count()) === 0, "a status page")
      expect(
        (await main()
          .getByText(/Failed payments|Current release/)
          .count()) === 0,
        "payments or a release",
      )
      await open("/overview?tab=problems")
      await has("This installation")
      expect((await p.locator('a[href="/releases"]').count()) === 0, "a Releases page")
      await open("/abuse?tab=reports")
      await p.locator("header").getByText("Blocked addresses").waitFor()
      await main().getByPlaceholder("Search by address or IP").waitFor()
      expect((await p.locator('a[href="/abuse"]').innerText()).trim() === "Blocked addresses", "the menu row name")
      expect((await p.getByRole("tablist").count()) === 0, "abuse reports tabs")
      const abusePage = p.locator("main")
      expect((await abusePage.getByText(/\babuse\b|\breports?\b/i).count()) === 0, "abuse reports text")
      await open("/errors")
      await main().getByPlaceholder("Paste a reference (support_…, request_…)").waitFor()
      expect((await p.getByRole("tab", { name: "All failures" }).count()) === 0, "an error tracker")
      await p.getByRole("tab", { name: "Bug reports" }).waitFor()
      await open("/analytics")
      await has("From sign-up to first use")
      await has("What they use")
      expect((await p.getByRole("tab", { name: "Website" }).count()) === 0, "a Website tab")
      expect((await main().getByText("PostHog").count()) === 0, "PostHog on a server without it")
      await shot("analytics-own")
    } finally {
      await p.context().close()
      p = ours
    }
  })
  await step("nothing yet: every list says so", async () => {
    const full = p
    p = await signedIn("admin-none")
    const lists = [
      ["/users", "No users yet."],
      ["/teams", "No teams yet."],
      ["/machines", "No machines yet."],
      ["/abuse", "No open reports."],
      ["/abuse?tab=blocked", "Nothing is blocked."],
      ["/regions", "No regions yet."],
      ["/announcements", "Nothing announced yet."],
      ["/errors", "Nothing failed in the last seven days."],
      ["/errors?tab=reports", "No bug reports."],
      ["/audit", "Nothing yet."],
      ["/analytics", "No numbers for this period yet."],
    ]
    try {
      for (const [path, said] of lists) {
        await open(path)
        await has(said)
      }
    } finally {
      p = full
    }
  })
  await step("analytics stands still whichever answer comes first, and no bar leaves its track", async () => {
    // Where the parts start, and how far the highest funnel bar reaches out of its track.
    const look = () =>
      p.evaluate(() => ({
        tops: [...document.querySelectorAll("main main section")].map((s) => Math.round(s.getBoundingClientRect().top)),
        over: Math.max(
          0,
          ...[...document.querySelectorAll("main main ol li > div:first-child")].flatMap((track) =>
            [...track.children].map((bar) => bar.offsetHeight - track.offsetHeight),
          ),
        ),
      }))
    // Once at full speed, so that the lists know their length.
    await open("/analytics")
    await has("/pricing")
    for (const [held, other] of [
      ["site", "297"],
      ["console", "/pricing"],
    ]) {
      const answer = Promise.withResolvers()
      const address = `**/api/v1/admin/analytics/${held}?*`
      await p.route(address, async (route) => {
        await answer.promise
        await route.fallback()
      })
      await p.goto(`${ORIGIN}/analytics`)
      await has(other)
      const early = await look()
      answer.resolve()
      await ready()
      const loaded = await look()
      await p.unroute(address)
      expect(
        early.over === 0 && loaded.over === 0 && String(early.tops) === String(loaded.tops),
        `${held} held: ${JSON.stringify({ early, loaded })}`,
      )
    }
  })
  await step("a failed read says what failed, its reference, and works again on Retry", async () => {
    fixture.failing.add("/v1/admin/accounts")
    await p.goto(`${ORIGIN}/users`)
    const block = p.locator("[data-error-block]")
    await block.waitFor({ timeout: 20000 })
    fixture.failing.clear()
    expect(/support_[0-9a-f-]{36}/.test(await block.textContent()), "no reference")
    await block.getByRole("button", { name: "Retry" }).click()
    await has("Mira Okonkwo")
  })

  // ---- lists
  await step("users: pages, search and filter are in the address, and a row opens its record", async () => {
    await open("/users")
    expect((await rows()) === 50, `${await rows()} rows`)
    await button("Next")
    await p.waitForURL(/after=/)
    await ready()
    await has("51–100 of 120")
    await button("Next")
    await has("101–120 of 120")
    const deep = p.url()
    expect((deep.match(/after=[^&]*/)?.[0] ?? "").split(/,|%2C/).length === 1, `more than one cursor in ${deep}`)
    await button("Previous")
    await has("51–100 of 120")
    // A link from someone else: this browser never passed the pages before.
    await p.evaluate(() => sessionStorage.clear())
    await p.goto(deep)
    await has("101–120 of 120")
    await button("Previous")
    await has("51–100 of 120")
    await button("Previous")
    await has("1–50 of 120")
    await main().getByPlaceholder("Search by name or email").fill("lindqvist")
    await p.waitForURL(/q=lindqvist/)
    await ready()
    await p.waitForFunction(() => document.querySelectorAll("main main tbody tr").length < 50)
    await row("jonas.lindqvist@studio.example.net").click()
    await p.waitForURL(`${ORIGIN}/users/usr_1001`)
    await has("The last payment failed")
    await open("/users?state=banned")
    expect((await rows()) === 1, "the State filter shows others")
  })
  await step("search opens a machine by name with Ctrl K, and an error by its reference", async () => {
    await searchKey()
    await dialog().getByPlaceholder("Email, name, id, address or IP").fill("raspberrypi")
    await dialog()
      .getByRole("option", { name: /^raspberrypi tomasz/ })
      .click()
    await p.waitForURL(`${ORIGIN}/machines/host_303`)
    await has("Update to 2026.12.20.1 failed")
    await open(`/errors/${reference("err")}`)
    await has("2026.12.20.1")
  })
  await step("a user's page: every tab opens", async () => {
    for (const [tab, said] of [
      ["Machines", "mira-macbook"],
      ["Tunnels", "Shop demo"],
      ["Own regions", ""],
      ["Sign-ins", "Firefox on macOS"],
      ["Errors", ""],
      ["History", ""],
    ]) {
      await open("/users/usr_1000")
      await p.getByRole("tab", { name: tab }).click()
      await ready()
      if (said) await has(said)
      expect((await p.locator("[data-error-block]").count()) === 0, `${tab} shows an error`)
    }
  })

  // ---- actions
  await step("ban: asks for the reason they read, shows their mail, needs the name typed; and lifting it", async () => {
    await open("/users")
    await inMenu("samuel.adeyemi@example.com", "Ban")
    await dialog()
      .getByLabel(/^Reason/)
      .fill(REASON)
    expect(
      (await dialog().locator("[data-mail-preview]").textContent()).includes(REASON),
      "their mail does not show the reason",
    )
    const [ban] = await confirm("Ban", {
      reason: REASON,
      note: "Same card as before",
      name: "samuel.adeyemi@example.com",
    })
    expect(
      ban.path === "/v1/admin/accounts/usr_1006/ban" && ban.body.note === "Same card as before",
      JSON.stringify(ban),
    )
    await gone()
    await row("samuel.adeyemi@example.com").getByRole("button", { name: "Banned" }).waitFor()
    await open("/users/usr_1006")
    await button("Lift ban")
    const [lift] = await confirm("Lift ban")
    expect(lift.path.endsWith("/unban"), lift.path)
  })
  await step("give an allowance, take it back, end one sign-in, sign out everywhere", async () => {
    await open("/users/usr_1000")
    await button("Give plan or allowance")
    await choose("What", "Extra traffic")
    const [given] = await confirm("Give", { reason: REASON, fields: { "Amount in GB": "250" } })
    expect(
      given.path === "/v1/admin/billing/workspaces/personal%3Ausr_1000/entitlements" && given.body.amount === 250e9,
      JSON.stringify(given),
    )
    await gone()
    await inMenu("Tunnels, limit 20", "Take back")
    expect((await confirm("Take back", { reason: REASON }))[0].body.grant_id === "gr_1", "the wrong allowance")
    await gone()
    await button("Sign out")
    expect((await confirm("Sign out everywhere", { reason: REASON }))[0].target === "usr_1000", "the wrong user")
    await open("/users/usr_1000?tab=sign-ins")
    await inMenu("Pixel 9", "End sign-in")
    expect((await confirm("End sign-in", { reason: REASON }))[0].body.session_id === "s2", "the wrong sign-in")
  })
  await step("abuse: a report is read, then its address blocked; a block is lifted; an IP is blocked", async () => {
    await open("/abuse")
    await row("free-games.tunnels.example.test").click()
    await button("Block", dialog())
    // The report has a Block button of its own: wait for the box over it.
    await dialog().getByRole("heading", { name: "Block free-games.tunnels.example.test" }).waitFor()
    const [block] = await confirm("Block", { reason: REASON, name: "free-games.tunnels.example.test" })
    expect(
      block.path === "/v1/admin/publications/free-games.tunnels.example.test/block" && block.body.report_id,
      JSON.stringify(block),
    )
    await gone()
    await p.getByRole("tab", { name: "Blocked" }).click()
    await inMenu("free-games.tunnels.example.test", "Unblock")
    expect((await confirm("Unblock"))[0].path.endsWith("/unblock"), "not unblocked")
    await gone()
    await button("Block")
    await dialog().getByLabel("Address or IP").fill("198.51.100.77")
    await dialog().getByRole("button", { name: "Continue" }).click()
    await dialog().getByText("Block 198.51.100.77").waitFor()
    expect((await confirm("Block", { reason: REASON }))[0].body.cidr === "198.51.100.77", "the wrong address")
  })
  await step("audit log: an entry shows its request ID, and the search and the times reach the server", async () => {
    await open("/audit")
    await p
      .getByRole("button", { name: /Sent phishing mail|banned/i })
      .first()
      .click()
    await dialog().getByText("Request ID").waitFor()
    await shot("audit-event")
    await p.keyboard.press("Escape")
    await open("/audit?q=user.banned&when=custom&from=2026-01-01T09:30&to=2030-01-01T17:45")
    await p.getByLabel("From", { exact: true }).waitFor()
    expect(
      (await p.getByLabel("From", { exact: true }).inputValue()) === "2026-01-01T09:30",
      "the time of day is not kept",
    )
    await shot("audit-times")
  })
  await step("regions: a node goes out of service, and is removed after its own ID is typed", async () => {
    await open("/regions")
    await row("Europe").click()
    await p.waitForURL(`${ORIGIN}/regions/eu`)
    await inMenu("eu-helsinki-1", "Take out of service")
    const out = await confirm("Take out", { reason: REASON })
    expect(out.length === 2 && out.every((w) => w.path.endsWith("/drain-move")), "not both jobs of the node")
    await gone()
    await row("eu-helsinki-1").getByRole("button", { name: "Running" }).waitFor({ state: "detached" })
    await inMenu("eu-helsinki-1", "Remove node")
    const removed = await confirm("Remove", { reason: REASON, name: "eu-helsinki-1" })
    expect(
      removed.length === 1 &&
        removed[0].method === "DELETE" &&
        removed[0].path === "/v1/admin/selfhost/servers/srv_eu-helsinki-1",
      JSON.stringify(removed),
    )
    await row("eu-helsinki-1").waitFor({ state: "detached" })
  })
  const sentLast = () => fixture.writes.at(-1)
  await step(
    "regions: Add node is a name, the ports, one line, a wait that names a closed port, then what it runs",
    async () => {
      const w = fixture.world("admin")
      await open("/regions/eu")
      await button("Add node")
      await dialog().locator("[data-protocol]").first().waitFor()
      const lines = await dialog().locator("[data-protocol] dd").allInnerTexts()
      expect(
        lines.join(" | ") === "80, 443, 7272, 7274, 7277, 10000-59999 | 443, 7273-7275, 10000-59999",
        lines.join(" | "),
      )
      await dialog().getByRole("button", { name: "What each port does" }).click()
      await dialog().locator("[data-port]").first().waitFor()
      expect((await dialog().locator("[data-port]").count()) === 11, "not every port")
      await dialog().getByLabel("Name").fill("Oslo")
      await dialog().getByLabel("Node ID").fill("osl-1")
      await shot("add-1-form")
      await dialog().getByRole("button", { name: "Get install command" }).click()
      await dialog().getByRole("heading", { name: "Run this command on Oslo" }).waitFor()
      expect(
        sentLast().path === "/v1/admin/selfhost/joins" &&
          sentLast().target === "eu" &&
          JSON.stringify(sentLast().body) === JSON.stringify({ region: "eu", node_id: "osl-1", name: "Oslo" }),
        JSON.stringify(sentLast()),
      )
      expect((await dialog().locator("code").count()) === 1, "not one command")
      await dialog().getByText("Waiting for the node").waitFor()
      await shot("add-2-line")
      w.join = {
        ...w.join,
        failure: "TCP 7272 on 203.0.113.7 does not answer. Open it in the node’s firewall and at your cloud provider.",
        ports: { rules: portRules(true, true, ["tcp 7272"]), checked_at: new Date().toISOString(), checking: false },
      }
      await dialog()
        .getByText(/TCP 7272 on 203.0.113.7 does not answer/)
        .waitFor()
      const closed = await dialog().locator("[data-closed-ports]").textContent()
      expect(
        closed.includes("To open it in the node’s own firewall with ufw:") &&
          closed.includes("sudo ufw allow proto tcp to any port 7272") &&
          !closed.includes("cloud provider"),
        closed,
      )
      expect((await dialog().locator('[data-protocol="tcp"]').textContent()).includes("Closed: 7272"), "not named")
      await dialog().getByRole("button", { name: "What each port does" }).click()
      expect((await dialog().locator('[data-port="UDP 443"]').textContent()).includes("Open"), "UDP 443 is missing")
      await dialog().locator("[data-closed-ports]").scrollIntoViewIfNeeded()
      await shot("add-3-closed-port")
      w.servers.push(
        selfhostServer("osl-1", "Oslo", "eu", ["relay_9", "edge_9"], {
          ports: { rules: portRules(true, true, ["tcp 7272"]), checked_at: new Date().toISOString(), checking: false },
        }),
      )
      w.nodes.push(
        ...["relay_9", "edge_9"].map((id, i) => ({
          ...w.nodes.at(-1),
          id,
          roles: [i ? "edge" : "relay"],
          endpoint_host: "eu-oslo-1.nodes.example.test",
          ready: true,
          carriers: 0,
        })),
      )
      w.join = { join_id: "join1", expires_at: w.join.expires_at, server_id: "srv_osl-1" }
      await dialog().getByText("Oslo is added").waitFor()
      expect(
        (await dialog().getByRole("switch", { name: "Tunnels" }).isChecked()) &&
          (await dialog().getByRole("switch", { name: "Relay" }).isChecked()),
        "a switch is off",
      )
      await shot("add-4-added")
      await dialog().getByRole("button", { name: "Check again" }).click()
      await dialog().locator("[data-closed-ports]").waitFor({ state: "detached" })
      expect(
        sentLast().path === "/v1/admin/selfhost/servers/srv_osl-1/port-check" && sentLast().target === "srv_osl-1",
        JSON.stringify(sentLast()),
      )
      await dialog().getByRole("button", { name: "Done" }).click()
      await gone()
      await row("Oslo").waitFor()
      await shot("region-page")
      expect(await p.evaluate(() => document.documentElement.scrollWidth <= innerWidth), "the page scrolls sideways")
    },
  )
  await step(
    "regions: a node’s panel shows its state as a dot beside the name, in words only when something is wrong",
    async () => {
      const nodes = fixture.world("admin").nodes.filter((n) => ["relay_2", "edge_2"].includes(n.id))
      const tip = () => p.locator('[data-slot="tooltip-content"]')
      const header = () => dialog().locator('[data-slot="sheet-header"]')
      const look = async (picture, server, name, word, said) => {
        await open("/regions/eu")
        await row(server).getByRole("button", { name }).click()
        const dot = header().getByRole("button", { name: word, exact: true })
        await dot.waitFor()
        expect((await header().locator("p").count()) === (said ? 1 : 0), `${word}: ${await header().innerText()}`)
        if (said) expect((await header().locator("p").innerText()) === said, await header().locator("p").innerText())
        expect((await tip().count()) === 0, `${word}: the tooltip is open before anyone asked`)
        await shot(picture)
        await p.setViewportSize({ width: 360, height: 800 })
        await dot.click()
        await tip().getByText(word).waitFor()
        await shot(`${picture}-360`)
        await p.setViewportSize({ width: 1440, height: 1000 })
      }
      await look("state-ready", "eu-helsinki-2", "Helsinki 2", "Ready")
      for (const node of nodes) node.in_rotation = false
      await look(
        "state-busy",
        "eu-helsinki-2",
        "Helsinki 2",
        "Busy, takes no new machines",
        "Busy, takes no new machines",
      )
      for (const node of nodes) delete node.in_rotation
      await look("state-down", "eu-frankfurt-1", "Frankfurt 1", "Not answering", "Not answering")
      // A finger, which no tooltip hovers for.
      const phone = await browser.newContext({ viewport: { width: 360, height: 800 }, hasTouch: true, isMobile: true })
      await phone.addCookies([
        { name: "pb-operator-session", value: "admin", url: ORIGIN },
        { name: "pb-admin-csrf", value: "csrf-fixture", url: ORIGIN },
      ])
      const touch = await phone.newPage()
      try {
        await touch.goto(`${ORIGIN}/regions/eu`)
        await touch.getByRole("button", { name: "Helsinki 2" }).tap()
        // A tap while the sheet still slides in can miss its button, as a finger's would.
        await touch.waitForFunction(
          () =>
            document
              .querySelector('[role="dialog"]')
              ?.getAnimations({ subtree: true })
              .every((a) => a.playState !== "running") &&
            !document.querySelector('[role="dialog"][data-starting-style]'),
        )
        await touch.getByRole("button", { name: "Ready", exact: true }).tap()
        await touch.locator('[data-slot="tooltip-content"]').getByText("Ready").waitFor()
      } finally {
        await phone.close()
      }
    },
  )
  await step("regions: a warning no row says stays a sentence", async () => {
    await open("/regions/eu")
    await row("eu-frankfurt-1").getByRole("button", { name: "Frankfurt 1" }).click()
    await dialog().getByText("No heartbeat for 12 minutes.").waitFor()
  })
  await step(
    "regions: a node’s panel asks before a job goes off, says the server’s refusal, and removes it",
    async () => {
      await open("/regions/eu")
      await row("eu-helsinki-2").getByRole("button", { name: "Helsinki 2" }).click()
      await dialog().getByRole("heading", { name: "Helsinki 2" }).waitFor()
      // A value past its warning is marked on its own row; no sentence repeats it.
      const marked = dialog().locator("[data-load]")
      await marked.first().waitFor()
      const value = (node, label) =>
        dialog().locator(`[data-load="${node}"] > div`).filter({ hasText: label }).locator("dd")
      expect(
        (await marked.count()) === 2 &&
          (await value("edge_2", "CPU").getByRole("img", { name: "Warning" }).count()) === 1,
        "the processor is not marked",
      )
      expect(
        (await value("relay_2", "Traffic this month").getByRole("img", { name: "Critical" }).count()) === 1,
        "the traffic is not marked",
      )
      expect(
        (await dialog()
          .getByText(/Sustained CPU|past the|slowed down/)
          .count()) === 0,
        "a sentence repeats a row, or speaks of other nodes",
      )
      await shot("panel")
      // The menu sits left of the close button, the same size and top, 8 px apart, and a long name stays out from under both.
      const header = async (width) => {
        await p.setViewportSize({ width, height: 844 })
        await p.waitForTimeout(400)
        const box = (locator) => locator.boundingBox()
        const [title, menu, close] = [
          await box(dialog().getByRole("heading").first()),
          await box(dialog().getByRole("button", { name: "More" })),
          await box(dialog().getByRole("button", { name: "Close" })),
        ]
        const said = JSON.stringify({ width, title, menu, close })
        expect(
          menu.y === close.y &&
            menu.width === close.width &&
            menu.height === close.height &&
            Math.round(close.x - menu.x - menu.width) === 8,
          said,
        )
        expect(title.x + title.width <= menu.x, said)
        expect(
          await dialog().evaluate((el) => el.scrollWidth <= el.clientWidth),
          `the panel scrolls sideways at ${width}`,
        )
      }
      await header(1440)
      const named = fixture.world("admin").servers.find((server) => server.id === "eu-helsinki-2")
      named.name = "Helsinki 2, the second rack in the northern hall of the old telephone exchange"
      await dialog()
        .getByRole("heading", { name: /telephone exchange/ })
        .waitFor({ timeout: 15_000 })
      await header(1440)
      await shot("panel-long-name")
      await header(360)
      await shot("panel-360")
      named.name = "Helsinki 2"
      await p.setViewportSize({ width: 1440, height: 1000 })
      await dialog().getByRole("heading", { name: "Helsinki 2", exact: true }).waitFor({ timeout: 15_000 })
      const alert = p.getByRole("alertdialog")
      await dialog().getByRole("switch", { name: "Relay" }).click()
      await alert.getByText("The region’s other nodes take over.").waitFor()
      await shot("switch-off")
      await alert.getByRole("button", { name: "Turn off" }).click()
      await alert.waitFor({ state: "detached" })
      expect(
        sentLast().method === "PATCH" &&
          JSON.stringify(sentLast().body) === '{"relay":false}' &&
          sentLast().target === "srv_eu-helsinki-2",
        JSON.stringify(sentLast()),
      )
      await dialog().getByText("Off on this node.").waitFor()
      // Every other node stops serving tunnels, so this is the last one.
      for (const other of fixture.world("admin").servers)
        if (other.id !== "eu-helsinki-2") other.tunnels = { on: true, ready: false }
      await open("/regions/eu")
      await row("eu-helsinki-2").getByRole("button", { name: "Helsinki 2" }).click()
      await dialog().getByRole("switch", { name: "Tunnels" }).click()
      await alert.getByText("No other node of this region serves tunnels.").waitFor()
      await shot("switch-off-last")
      await alert.getByRole("button", { name: "Turn off" }).click()
      await alert.getByText("Add another node there first, or turn the region off.").waitFor()
      for (const width of [390, 1440]) {
        await p.setViewportSize({ width, height: 1000 })
        await p.waitForTimeout(300)
        expect(
          await alert.evaluate((el) => el.scrollWidth <= el.clientWidth),
          `the refusal spills out of the question at ${width}`,
        )
      }
      await shot("switch-off-refused")
      await alert.getByRole("button", { name: "Cancel" }).click()
      await alert.waitFor({ state: "detached" })
      expect(await dialog().getByRole("switch", { name: "Tunnels" }).isChecked(), "the switch stays off")
      await dialog().getByRole("button", { name: "Remove node" }).click()
      const removed = await confirm("Remove", { reason: REASON, name: "eu-helsinki-2" })
      expect(removed[0].method === "DELETE", JSON.stringify(removed))
      await gone()
      await row("eu-helsinki-2").waitFor({ state: "detached" })
    },
  )
  await step("releases: raise the oldest allowed version", async () => {
    await open("/releases")
    await inMenu("Edge", "Change")
    const [w] = await confirm("Save", { reason: REASON, fields: { Version: "2026.12.11.2" } })
    expect(w.body.minimum_version === "2026.12.11.2", JSON.stringify(w))
  })
  await step("announcements: show one and take it back", async () => {
    await open("/announcements")
    await button("New announcement")
    const [w] = await confirm("Show it", { fields: { Title: "New region: Oslo" } })
    expect(w.body.title === "New region: Oslo" && w.body.audience_kind === "all", JSON.stringify(w))
    await gone()
    await row("New region: Oslo").waitFor()
  })
  await step("problems: retry a mail, and tell users", async () => {
    await open("/overview?tab=problems")
    await Promise.all([
      p.waitForResponse((r) => r.url().endsWith("/mail_1/redrive")),
      main().locator("[data-retry=mail_1]").getByRole("button", { name: "Retry" }).click(),
    ])
    expect(fixture.writes.at(-1).path === "/v1/admin/transactional-mails/mail_1/redrive", fixture.writes.at(-1).path)
    await main().getByRole("button", { name: "Tell users" }).first().click()
    await dialog().getByText("What is affected").waitFor()
  })
  await step("settings: an invited operator gets a link, shown once", async () => {
    await open("/settings")
    await button("Invite operator")
    await dialog().getByLabel("Email").fill("second@example.test")
    await dialog().getByRole("button", { name: "Make the link" }).click()
    const link = await dialog().locator("[data-secret]").textContent()
    expect(link.includes("/login#invite=invite-FIXTURE-token&email=second%40example.test"), link)
    expect(await dialog().getByRole("button", { name: "Done" }).isDisabled(), "it closes before it was saved")
    await p.keyboard.press("Escape")
    await p.mouse.click(5, 5)
    expect(await dialog().locator("[data-secret]").isVisible(), "Escape or an outside click closed the one-time value")
  })
  await step("settings: an operator changes their name, and the menu shows it", async () => {
    await open("/settings?tab=me")
    await button("Change")
    await dialog().getByLabel("Name").fill("Ravi K. Menon")
    await dialog().getByRole("button", { name: "Change name" }).click()
    await gone()
    await p.locator("[data-operator-name]").filter({ hasText: "Ravi K. Menon" }).waitFor()
  })
  await step("settings: a new password needs the present one and a fresh code", async () => {
    await open("/settings?tab=me")
    await main().getByRole("button", { name: "Change", exact: true }).nth(1).click()
    const send = dialog().getByRole("button", { name: "Change password" })
    await dialog().getByLabel("Present password").fill("correct horse battery")
    await dialog().getByLabel("New password").fill("an even longer password")
    expect(await send.isDisabled(), "it works without a code")
    await dialog().getByLabel("6-digit code").fill("123456")
    await gone()
  })
  await step("emergency: starting needs the reason, the phrase and a code, then shows the running step", async () => {
    Object.assign(fixture.world("admin").emergency, { ready: true, run: undefined })
    await open("/settings?tab=emergency")
    await button("Replace the keys")
    await dialog().getByLabel("6-digit code").fill("123456")
    const [w] = await confirm("Replace the keys", { reason: "A laptop was stolen", name: "BREAK GLASS" })
    expect(w.body.phrase === "BREAK GLASS" && w.body.totp_code === "123456", "the start was not confirmed")
    await has("Wait for the machines")
    fixture.world("admin").emergency.run = emergencyRun("done")
    await open("/settings?tab=emergency")
    await has("Tell customers")
  })
  await step("emergency: a server that made its keys makes the new ones, and takes the old ones away", async () => {
    const emergency = fixture.world("admin").emergency
    Object.assign(emergency, { ready: false, own: true, run: undefined })
    await open("/settings?tab=emergency")
    await button("Make new keys")
    await shot("admin-emergency-make-keys")
    await dialog().getByLabel("6-digit code").fill("123456") // the sixth digit sends the form
    await gone()
    const made = sentLast()
    expect(made.path === "/v1/admin/breakglass/keys" && made.body.totp_code === "123456", JSON.stringify(made))
    emergency.run = emergencyRun("done", true)
    await open("/settings?tab=emergency")
    await button("Remove")
    await dialog().getByRole("button", { name: "Remove" }).click()
    await gone()
    expect(sentLast().path === "/v1/admin/breakglass/keys/drop-old", JSON.stringify(sentLast()))
    Object.assign(emergency, { ready: false, own: false, run: undefined })
  })

  await step(
    "three plans and their extras, one row each; each opens, and what it includes and costs can change; nothing of it on a server that sells nothing",
    async () => {
      await open("/settings?tab=plans")
      await row("SAML").getByText("$125 a month, $1,250 a year").waitFor()
      await row("Pro").getByText("$8 a month, $80 a year").waitFor()
      await row("Team").getByText("$15 a month, $150 a year, per seat").waitFor()
      expect((await rows()) === 5, `${await rows()} rows`)
      await p.getByRole("button", { name: "Pro", exact: true }).click()
      await dialog().getByLabel("Tunnels", { exact: true }).fill("20")
      await dialog().getByText("36 customers use more now.").waitFor()
      await dialog().getByText("Nothing stops").waitFor()
      const [w] = await confirm("Save", { fields: { "Price a month ($)": "10", "Traffic a month (GB)": "200" } })
      expect(
        w.path === "/v1/admin/plans/pro" &&
          w.body.limits.publications === 20 &&
          w.body.limits.traffic_bytes === 2e11 &&
          w.body.price_month === 1000 &&
          w.body.price_year === 8000 &&
          w.body.revision === 4,
        JSON.stringify(w),
      )
      await gone()
      await row("Pro").getByText("$10 a month, $80 a year").waitFor()
      await p.getByRole("button", { name: "Team", exact: true }).click()
      expect(
        (await dialog().getByText("Safety limit, sold as unlimited.").count()) === 3,
        "a team’s safety limits are not named",
      )
      await p.keyboard.press("Escape")
      await gone()
      const sold = p
      p = await signedIn("admin-none")
      await open("/settings")
      expect((await p.getByRole("tab", { name: "Plans" }).count()) === 0, "plans on a server that sells nothing")
      await p.context().close()
      p = sold
    },
  )

  await step(
    "maintenance: the server’s name turns it on, every page says so, text and end change, switching off ends it",
    async () => {
      await open("/settings?tab=emergency")
      await button("Turn on")
      await dialog().getByLabel("What people read").fill("We are moving the database.")
      const later = new Date(Date.now() + 48 * 3_600_000).toISOString().slice(0, 16)
      await dialog().getByLabel("Expected back").fill(later)
      await dialog()
        .getByLabel(/^Reason/)
        .fill(REASON)
      await dialog().getByLabel(/^Type/).fill("127.0.0.1")
      await dialog()
        .getByText(/^Your time \(/)
        .waitFor()
      await shot("admin-maintenance-dialog")
      await shotPair("admin-maintenance-dialog")
      await dialog().getByLabel(/^Type/).fill("")
      const [on] = await confirm("Turn on", { reason: REASON, name: "127.0.0.1" })
      expect(
        on.method === "PUT" &&
          on.target === "maintenance" &&
          on.body.on === true &&
          on.body.text === "We are moving the database." &&
          Date.parse(on.body.expected_end) > Date.now(),
        JSON.stringify(on),
      )
      await gone()
      const bar = p.locator("[data-maintenance-bar]")
      await bar.getByText("3 of 3 servers").waitFor()
      for (const path of ["/overview", "/users", "/users/usr_1000", "/regions", "/audit"]) {
        await open(path)
        await bar.getByText("by root@example.test").waitFor()
      }
      await open("/overview")
      await shot("admin-maintenance-bar")
      await p.setViewportSize({ width: 390, height: 844 })
      expect(
        await p.evaluate(() => document.documentElement.scrollWidth <= innerWidth),
        "the bar scrolls sideways on a phone",
      )
      await shot("admin-maintenance-phone")
      await p.setViewportSize({ width: 1440, height: 1000 })
      await bar.getByRole("link", { name: "Manage" }).click()
      await main().getByText("We are moving the database.").waitFor()
      await shot("admin-maintenance-on")
      await button("Change")
      expect(
        (await dialog().getByLabel("What people read").inputValue()) === "We are moving the database.",
        "the text is not filled in",
      )
      const [changed] = await confirm("Save", {
        reason: REASON,
        fields: { "What people read": "Nearly done.", "Expected back": "" },
      })
      expect(
        changed.body.on === true && changed.body.text === "Nearly done." && changed.body.expected_end === null,
        JSON.stringify(changed),
      )
      await gone()
      await button("Turn off")
      const [off] = await confirm("Turn off", { reason: REASON })
      expect(off.body.on === false, JSON.stringify(off))
      await gone()
      await bar.waitFor({ state: "detached" })
    },
  )
  await step(
    "maintenance by a file on one machine: the bar names it and the command, although the switch is off",
    async () => {
      Object.assign(fixture.world("admin").maintenance, {
        servers_on: 1,
        servers_on_by_file: ["server-2.example.test"],
      })
      await open("/users")
      const bar = p.locator("[data-maintenance-bar]")
      await bar.getByText("Some servers are in maintenance").waitFor()
      await bar.getByText("server-2.example.test").waitFor()
      await bar.getByText("paperboat-server maintenance off").waitFor()
      await shot("admin-maintenance-by-file")
      // The server reads the switch for the page it makes, so the bar does not push the page down later.
      await p.route("**/api/v1/admin/maintenance", () => {})
      await open("/analytics")
      expect(await bar.isVisible(), "no bar before the browser has its answer")
      await p.unroute("**/api/v1/admin/maintenance")
      Object.assign(fixture.world("admin").maintenance, { servers_on: 0, servers_on_by_file: [] })
    },
  )
  await step(
    "maintenance: other roles ask nothing and see no bar, and a switch that can’t be read breaks no page",
    async () => {
      Object.assign(fixture.world("support").maintenance, { on: true })
      const root = p
      p = await signedIn("support")
      const asked = []
      p.on("request", (r) => r.url().includes("/admin/maintenance") && asked.push(r.url()))
      await open("/users")
      await p.waitForTimeout(500)
      expect(
        asked.length === 0 && (await p.locator("[data-maintenance-bar]").count()) === 0,
        "support asked for the switch",
      )
      await p.context().close()
      p = root
      fixture.failing.add("/v1/admin/maintenance")
      await open("/users")
      await has("Mira Okonkwo")
      expect((await p.locator("[data-maintenance-bar]").count()) === 0, "a bar without an answer")
      fixture.failing.delete("/v1/admin/maintenance")
    },
  )

  await step("private access domains: add one, see its records, make it the default, remove it", async () => {
    const domain = "boats.example.net"
    await open("/settings?tab=domains")
    await row("boats.example.test").getByText("Default", { exact: true }).filter({ visible: true }).waitFor()
    expect(
      (await main()
        .getByRole("button", { name: /^Actions for/ })
        .count()) === 0,
      "the server's own can go",
    )
    await button("Add domain")
    await dialog().getByLabel("Domain", { exact: true }).fill(domain)
    await dialog().getByText(`homelab.${domain}`).waitFor()
    await dialog().getByRole("button", { name: "Add domain", exact: true }).click()
    await dialog().getByText("Being checked").waitFor()
    expect((await dialog().locator("[data-dns-record]").count()) === 2, "not two records")
    await shot("private-domains-records")
    const added = fixture.writes.at(-1)
    expect(added.body.hostname === domain && added.body.purpose === "private", JSON.stringify(added))
    await p.keyboard.press("Escape")
    await gone()
    const menu = async (hostname, entry) => {
      await row(hostname)
        .getByRole("button", { name: `Actions for ${hostname}` })
        .click()
      await p.getByRole("menuitem", { name: entry }).click()
    }
    await menu(domain, "Make default")
    await row(domain).getByText("Default", { exact: true }).filter({ visible: true }).waitFor()
    await row(domain).getByText("Being checked").filter({ visible: true }).waitFor()
    await shot("private-domains-waiting")
    await row(domain).getByRole("button", { name: domain, exact: true }).click()
    await dialog().getByRole("button", { name: "Check now" }).click()
    await dialog().getByRole("button", { name: "Works" }).waitFor()
    await p.keyboard.press("Escape")
    await gone()
    await shot("private-domains")
    await menu("boats.example.test", "Make default")
    await row("boats.example.test").getByText("Default", { exact: true }).filter({ visible: true }).waitFor()
    await menu(domain, "Remove")
    await p.getByRole("alertdialog").getByRole("button", { name: "Remove domain" }).click()
    await row(domain).waitFor({ state: "detached" })
  })

  // ---- roles
  await step("text sits in the middle of its box on every page, desktop and phone", async () => {
    const paths = [
      "overview",
      "overview?tab=problems",
      "overview?tab=status",
      "errors",
      "errors?tab=tracker",
      "errors?tab=reports",
      `errors/${reference("err")}`,
      "users",
      "users/usr_1000",
      "teams",
      "teams/team_200",
      "machines",
      "machines/host_303",
      "abuse",
      "abuse?tab=blocked",
      "regions",
      "regions/eu",
      "releases",
      "announcements",
      "analytics",
      "audit",
      "settings",
      "settings?tab=server",
      "settings?tab=domains",
      "settings?tab=plans",
      "settings?tab=me",
      "settings?tab=emergency",
    ]
    const off = []
    let texts = 0
    const context = p.context()
    const look = async () => {
      const page = await context.newPage()
      for (let path; (path = paths.shift());) {
        await page.goto(`${ORIGIN}/${path}`)
        await page.locator("main main").waitFor()
        await page.waitForFunction(() => !document.querySelector('[data-state="loading"], main [data-slot="skeleton"]'))
        await page.evaluate(() => document.fonts.ready)
        for (const width of [1440, 390]) {
          await page.setViewportSize({ width, height: 1000 })
          await page.waitForTimeout(100)
          const found = await page.evaluate(measure)
          texts += found.length
          off.push(
            ...found
              .filter((text) => Math.abs(text.off) > limit)
              .map(
                (text) =>
                  `${text.kind} ${text.size}px in ${text.height}px ${text.off} (${path} at ${width}: ${text.text})`,
              ),
          )
        }
      }
      await page.close()
    }
    await Promise.all([look(), look(), look(), look()])
    expect(texts > 100 && !off.length, `${off.length} of ${texts} are off: ${off.slice(0, 8).join("; ")}`)
  })
  await step("support sees customers only, without what they may not do", async () => {
    p = await signedIn("support")
    await p.goto(ORIGIN)
    await p.waitForURL(/\/overview/)
    await has("Machines")
    expect(
      (await p.getByRole("tab").count()) === 0 &&
        (await main()
          .getByText(/Direct traffic|Relay traffic|Edge traffic|Servers|Current release/)
          .count()) === 0,
      "the overview shows what they can't open",
    )
    await open("/users")
    await has("Mira Okonkwo")
    expect(
      (await p.locator('a[href="/regions"], a[href="/audit"], a[href="/analytics"], a[href="/releases"]').count()) ===
        0,
      "the menu shows pages they can't open",
    )
    await row("Mira Okonkwo").getByRole("button", { name: "Actions" }).click()
    expect((await p.getByRole("menuitem", { name: "Ban" }).count()) === 0, "support may ban")
    await p.goto(`${ORIGIN}/audit`)
    await p.locator("[data-error-block]").waitFor()
  })
  await step("signing out ends the session and asks to sign in again", async () => {
    await p.goto(`${ORIGIN}/users`)
    const signOut = async () => {
      await p.locator("[data-operator-name]").click()
      await p.getByRole("menuitem", { name: "Sign out" }).click()
    }
    fixture.failing.add("/v1/operator/logout")
    await signOut()
    await p.getByText("Couldn’t sign out").waitFor()
    expect(p.url().endsWith("/users"), "it looks signed out although the session lives")
    fixture.failing.clear()
    await signOut()
    await p.waitForURL(/\/login/)
  })
  // ---- a server someone runs themselves
  await step("a one-time link and the way back from a provider are used once and sign in to the panel", async () => {
    const sent = []
    const visitor = async (path) => {
      p = await signedIn("nobody-selfhost")
      p.on("request", (r) => {
        const { pathname } = new URL(r.url())
        if (r.method() === "POST" && /\/(use|callback)$/.test(pathname)) sent.push([pathname, r.postDataJSON()])
      })
      await p.goto(ORIGIN + path)
    }
    await visitor("/link#token=link-FIXTURE-token")
    await p.getByRole("heading", { name: "Create the first admin" }).waitFor()
    expect(!p.url().includes("token"), "the token stays in the address bar")
    expect(sent.length === 0, "opening the link used it")
    await p.getByLabel("Name").fill("Lisa")
    await p.getByLabel("Password").fill("a sufficiently long password")
    await p.getByRole("button", { name: "Continue" }).click()
    await p.waitForURL(/\/overview/)
    await visitor("/login/provider/company?code=code-FIXTURE&state=state-FIXTURE")
    await p.waitForURL(/\/overview/)
    const wanted = [
      [
        "/api/v1/auth/links/use",
        { token: "link-FIXTURE-token", name: "Lisa", password: "a sufficiently long password" },
      ],
      ["/api/v1/auth/providers/company/callback", { code: "code-FIXTURE", state: "state-FIXTURE" }],
    ]
    expect(JSON.stringify(sent) === JSON.stringify(wanted), `sent ${JSON.stringify(sent)}`)
  })
  p = await signedIn("admin-selfhost")
  await step("on a phone the two picked times stack and the stopped update's two buttons share a row", async () => {
    try {
      for (const width of [390, 360]) {
        await p.setViewportSize({ width, height: 800 })
        const still = () => p.evaluate(() => document.documentElement.scrollWidth <= innerWidth)
        await open("/audit?when=custom")
        const [from, to] = [
          await p.getByLabel("From", { exact: true }).boundingBox(),
          await p.getByLabel("To", { exact: true }).boundingBox(),
        ]
        expect(
          to.y > from.y && from.width === to.width && from.x + from.width <= width && (await still()),
          JSON.stringify({ width, from, to }),
        )
        await shot(`audit-pick-${width}`)
        await open("/settings?tab=updates")
        for (const label of ["Running version", "New version", "Released"])
          await main().locator("dt").getByText(label, { exact: true }).waitFor()
        const named = (name) => main().getByRole("button", { name }).boundingBox()
        const [on, again] = [await named("Continue with the others"), await named("Retry")]
        expect(
          on.y === again.y && Math.abs(on.width - again.width) < 1 && (await still()),
          JSON.stringify({ width, on, again }),
        )
        await shot(`update-stopped-${width}`)
      }
    } finally {
      await p.setViewportSize({ width: 1440, height: 1000 })
    }
  })
  await step(
    "approve and decline everybody ask until nobody is left, for those who waited at the first request",
    async () => {
      const world = fixture.world("admin-selfhost")
      const before = world.users
      const twice = (sent, what) =>
        expect(
          JSON.stringify(sent.map((w) => [w.path, w.target, w.body.before])) ===
            JSON.stringify([
              [`/v1/admin/users/${what}-waiting`, "users", undefined],
              [`/v1/admin/users/${what}-waiting`, "users", "2026-12-31T10:00:00.123456Z"],
            ]),
          JSON.stringify(sent),
        )
      try {
        await open("/users?state=waiting")
        expect((await rows()) === 2, `${await rows()} people wait`)
        await button("Decline all")
        twice(await confirm("Decline all"), "decline")
        await gone()
        await has("No users match.")
        expect(
          (await main().getByRole("button", { name: "Decline all" }).count()) === 0,
          "Decline all is still offered",
        )
        world.users = before
        await open("/settings?tab=sign-in")
        await button("Change")
        await choose("Approval", "Automatic")
        await dialog().getByText("Approve the 2 waiting now too").click()
        const [rules, ...asked] = await confirm("Save")
        expect(
          rules.path === "/v1/admin/settings/sign-in" && rules.body.rules.automatic_approval,
          JSON.stringify(rules),
        )
        twice(asked, "approve")
        await gone()
      } finally {
        world.users = before
      }
    },
  )
  await step("open invitations stand before the users: found, a new link, and revoked", async () => {
    const world = fixture.world("admin-selfhost")
    const before = world.invitations
    const size = p.viewportSize()
    const [server, team] = before
    const act = async (email, entry) => {
      await row(email).getByRole("button", { name: "Actions" }).click()
      await p.getByRole("menuitem", { name: entry, exact: true }).click()
      await dialog().waitFor()
    }
    try {
      await p.setViewportSize({ width: 1280, height: 800 })
      await open("/users")
      await row(team.email).getByText(`Invited to ${team.team_name}`, { exact: true }).waitFor()
      const first = await main().locator("tbody tr").allTextContents()
      expect(
        first.length === 2 + world.users.length &&
          first[0].includes(server.email) &&
          /Ends in 7 days/.test(first[0]) &&
          /Sent 2 hours ago/.test(first[0]) &&
          first[1].includes(team.email),
        JSON.stringify(first),
      )
      // The address stands in the row once, at every width.
      const once = async (label) => {
        const text = await row(team.email).innerText()
        expect(text.split(team.email).length === 2 && text.split("Invited").length === 2 && text.includes(label), text)
      }
      await once(`Invited to ${team.team_name}`)
      await shot("users-invited")
      await p.setViewportSize({ width: 360, height: 800 })
      await once("Invited")
      await shot("users-invited-360")
      await p.setViewportSize({ width: 1280, height: 800 })
      await open(`/users?q=${team.email.slice(0, 8)}`)
      expect((await rows()) === 1, `the search finds ${await rows()}`)
      await open("/users?state=active")
      expect((await row(server.email).count()) === 0, "an invitation among the active users")
      await open("/users?state=invited")
      expect((await rows()) === 2, `${await rows()} are invited`)
      await act(team.email, "New link")
      await dialog().getByText("The old one stops working.").waitFor()
      await shot("users-invited-new-link")
      await dialog().getByRole("button", { name: "Make the link", exact: true }).click()
      await dialog().locator("[data-secret]").waitFor()
      const again = fixture.writes.at(-1)
      expect(
        again.path === "/v1/admin/users/invitations" &&
          again.body.email === team.email &&
          again.body.team_id === team.team_id,
        JSON.stringify(again),
      )
      // A new link for an invitation to the server gives it another ID; the dialog stays until the link is copied.
      await open("/users?state=invited")
      await act(server.email, "New link")
      const listed = p.waitForResponse(
        (r) => r.request().method() === "GET" && r.url().includes("/v1/admin/users/invitations"),
      )
      await dialog().getByRole("button", { name: "Make the link", exact: true }).click()
      await (await listed).finished()
      await p.waitForTimeout(500)
      expect(await dialog().locator("[data-secret]").isVisible(), "the new link went away before it was copied")
      await open("/users?state=invited")
      await act(server.email, "Revoke")
      await shot("users-invited-revoke")
      const [revoked] = await confirm("Revoke")
      expect(
        revoked.method === "DELETE" &&
          revoked.path === `/v1/admin/users/invitations/${server.id}_new` &&
          revoked.target === `${server.id}_new`,
        JSON.stringify(revoked),
      )
      await gone()
      await p.waitForFunction(() => document.querySelectorAll("main main tbody tr").length === 1)
    } finally {
      world.invitations = before
      await p.setViewportSize(size)
    }
  })
  await step("overview lists each machine with its problem title, and clicking opens those problems", async () => {
    const list = selfhostReads["/v1/admin/main-servers"]
    const before = structuredClone(list)
    const snap = async (name) => {
      if (!process.env.SHOTS) return
      const size = p.viewportSize()
      for (const view of [
        { width: 1280, height: 800 },
        { width: 360, height: 800 },
      ]) {
        await p.setViewportSize(view)
        for (const colorScheme of ["dark", "light"]) {
          await p.emulateMedia({ colorScheme })
          await p.waitForTimeout(400)
          await p.screenshot({ path: `${process.env.SHOTS}/${name}-${view.width}-${colorScheme}.png` })
        }
      }
      await p.setViewportSize(size)
    }
    try {
      list.machines = [
        {
          ...before.machines[0],
          machine_id: "m_anvit",
          name: "anvit",
          parts: ["server", "database", "console", "admin", "storage", "node", "watcher"],
          problems: 1,
          open_problems: [
            {
              problem_id: "p_disk",
              key: "disk:m_anvit:/",
              title: "anvit disk is 93% full",
              detail: "Machine. Full in about 2 days.",
              level: "now",
              since: new Date(Date.now() - 2 * 3_600_000).toISOString(),
            },
          ],
        },
      ]
      list.elsewhere = []
      await open("/overview")
      await main().getByRole("heading", { name: "Servers", exact: true }).waitFor()
      expect((await main().getByRole("heading", { name: "Service", exact: true }).count()) === 0, "still says Service")
      const service = main().locator("[data-service]")
      expect((await service.getAttribute("data-service")) === "1", "expected one machine row")
      const text = await service.innerText()
      expect(
        text.includes("anvit") &&
          text.includes("Server, database, console, admin panel, file storage") &&
          text.includes("anvit disk is 93% full") &&
          !/Has a problem|Mail|Watcher|Tunnels and relay/.test(text),
        text.replaceAll("\n", " | "),
      )
      for (const width of [1280, 360]) {
        await p.setViewportSize({ width, height: 800 })
        expect(
          await p.evaluate(() => document.documentElement.scrollWidth <= innerWidth),
          `overview scrolls sideways at ${width}`,
        )
      }
      await snap("overview-servers")
      await service.getByRole("link", { name: "anvit" }).click()
      await p.waitForURL(`${ORIGIN}/servers?machine=m_anvit`)
      await ready()
      const problems = dialog().locator("[data-machine-problems]")
      await problems.waitFor()
      const dialogText = await dialog().innerText()
      expect(
        dialogText.includes("anvit disk is 93% full") &&
          dialogText.includes("Machine. Full in about 2 days.") &&
          !dialogText.includes("Open problems"),
        dialogText.replaceAll("\n", " | "),
      )
      const fullRuns = "Server, database, console, admin panel, file storage, tunnels and relay, watcher"
      for (const width of [1280, 360]) {
        await p.setViewportSize({ width, height: 800 })
        expect(
          await dialog().evaluate((el) => el.scrollWidth <= el.clientWidth),
          `machine dialog scrolls sideways at ${width}`,
        )
        const runsCell = await dialog()
          .locator("dl > div")
          .filter({ has: p.locator("dt", { hasText: /^Runs$/ }) })
          .locator("dd > div")
          .evaluate((el) => ({
            text: el.textContent,
            cut: el.scrollWidth > el.clientWidth || getComputedStyle(el).textOverflow === "ellipsis",
          }))
        expect(runsCell.text === fullRuns && !runsCell.cut, `Runs at ${width}: ${JSON.stringify(runsCell)}`)
      }
      await snap("server-dialog-problem")
      await p.keyboard.press("Escape")
      await gone()
      await row("anvit").getByRole("button", { name: "anvit disk is 93% full", exact: true }).waitFor()
    } finally {
      Object.assign(list, before)
      await p.setViewportSize({ width: 1440, height: 1000 })
    }
  })
  await step("a machine says whether backups are on and which folder to copy", async () => {
    const list = selfhostReads["/v1/admin/main-servers"]
    const before = structuredClone(list)
    const opened = async () => {
      await open("/servers")
      await main().getByRole("button", { name: "db-1" }).first().click()
      return dialog().innerText()
    }
    try {
      await open("/servers")
      await shot("machine-elsewhere")
      expect(/Backups\s+On/.test(await opened()), "backups are not said to be on")
      // The same machine keeps the files too, and nobody backs its database up.
      Object.assign(list.machines[1], {
        parts: ["database", "storage"],
        backup: undefined,
        storage_folder: "/var/lib/paperboat-selfhost/storage",
      })
      list.elsewhere = []
      const said = await opened()
      expect(
        /Backups\s+Off/.test(said) && said.includes("/var/lib/paperboat-selfhost/storage"),
        said.replaceAll("\n", " | "),
      )
      await shot("machine-panel")
    } finally {
      Object.assign(list, before)
    }
  })
  await step("Add server says before the command is made that the error tracker stops Paperboat shortly", async () => {
    await open("/servers")
    await button("Add server")
    const away = dialog().getByText("Paperboat is away for a few seconds")
    await dialog().getByRole("checkbox", { name: "Console" }).click()
    expect((await away.count()) === 0, "said for the console too")
    await dialog().getByRole("checkbox", { name: "Console" }).click()
    await dialog().getByRole("checkbox", { name: "Error tracker" }).click()
    await away.waitFor()
    await shot("add-server-tracker")
    const asked = p.waitForRequest((r) => r.method() === "POST" && r.url().endsWith("/main-servers/join-codes"))
    await dialog().getByRole("button", { name: "Get install command" }).click()
    const body = (await asked).postData()
    expect(body === JSON.stringify({ parts: ["tracker"] }), body)
    await dialog().getByRole("heading", { name: "Run this command on the new server" }).waitFor()
    await shot("add-server-command")
  })
  await step("settings that are one choice are changed in their row, and the regions can be put in order", async () => {
    await open("/settings?tab=updates")
    await p.getByRole("switch", { name: "Update by itself" }).click()
    await p.waitForTimeout(300)
    expect(sentLast().path === "/v1/admin/updates/settings" && sentLast().body.automatic === true, "not saved")
    await main()
      .getByRole("button", { name: /^Move .* down$/ })
      .first()
      .click()
    await p.waitForTimeout(300)
    expect(sentLast().body.region_order?.length > 1, JSON.stringify(sentLast()))
    await open("/settings?tab=sign-in")
    await p.getByRole("switch", { name: "Sign in with a password" }).click()
    await dialog().getByText("could not sign in any more").waitFor()
    await p.keyboard.press("Escape")
    await gone()
  })
  await step("Add and Change provider show both callback addresses before saving", async () => {
    await open("/settings?tab=sign-in")
    let posted
    await p.route("**/v1/admin/settings/sign-in/providers", async (route) => {
      if (route.request().method() !== "POST") return route.continue()
      posted = JSON.parse(route.request().postData() ?? "{}")
      await route.fulfill({
        status: 201,
        contentType: "application/json",
        body: JSON.stringify({
          data: {
            ...posted,
            callback_url: `https://app.boat.example.test/login/provider/${posted.provider_id}`,
            admin_callback_url: `https://admin.boat.example.test/login/provider/${posted.provider_id}`,
            sign_out_url: `https://api.boat.example.test/v1/auth/providers/${posted.provider_id}/sign-out`,
          },
        }),
      })
    })
    await button("Add provider")
    const cb = dialog().locator("[data-provider-callbacks]")
    await cb.getByText("Callback address", { exact: true }).waitFor()
    await cb.getByText("Admin callback address", { exact: true }).waitFor()
    await cb.getByText("https://app.boat.example.test/login/provider/0123456789abcdef").waitFor()
    await cb.getByText("https://admin.boat.example.test/login/provider/0123456789abcdef").waitFor()
    await cb.getByRole("button", { name: "Copy callback address" }).waitFor()
    await cb.getByRole("button", { name: "Copy admin callback address" }).waitFor()
    await cb.getByText("Sign-out address", { exact: true }).waitFor()
    await cb.getByText("https://api.boat.example.test/v1/auth/providers/0123456789abcdef/sign-out").waitFor()
    await cb.getByRole("button", { name: "Copy sign-out address" }).waitFor()
    const aboveFields = await dialog().evaluate((el) => {
      const box = el.querySelector("[data-provider-callbacks]")
      const input = el.querySelector("input")
      return Boolean(box && input && box.compareDocumentPosition(input) & Node.DOCUMENT_POSITION_FOLLOWING)
    })
    expect(aboveFields, "callback addresses are not above the fields")
    await shotPair("admin-provider-add")
    await dialog().getByLabel("Name").fill("Okta")
    await dialog().getByLabel("Issuer address").fill("https://okta.example.test")
    await dialog().getByLabel("Client ID").fill("okta-client")
    await dialog().getByLabel("Client secret").fill("okta-secret")
    await dialog().getByRole("button", { name: "Add", exact: true }).click()
    await gone()
    expect(posted?.provider_id === "0123456789abcdef", JSON.stringify(posted))
    await p.unroute("**/v1/admin/settings/sign-in/providers")
    await inMenu("Pocket ID", "Change")
    const editCb = dialog().locator("[data-provider-callbacks]")
    await editCb.getByText("https://app.boat.example.test/login/provider/company").waitFor()
    await editCb.getByText("https://admin.boat.example.test/login/provider/company").waitFor()
    await p.keyboard.press("Escape")
    await gone()
  })
  await step("the mail server is set, tested, changed and removed, and setup is told in plain names", async () => {
    const mail = selfhostReads["/v1/admin/settings/mail"]
    const before = structuredClone(mail)
    const menu = async (name) => {
      await main().getByRole("button", { name: "Mail server actions" }).click()
      await p.getByRole("menuitem", { name }).click()
      await dialog().waitFor()
    }
    const fits = () => p.evaluate(() => document.documentElement.scrollWidth <= window.innerWidth)
    const sent = (method) =>
      p.waitForRequest((r) => r.method() === method && r.url().endsWith("/v1/admin/settings/mail"))
    let answer = { json: { data: { sent_to: "root@example.test" } } }
    await p.route("**/v1/admin/settings/mail/test", (route) => route.fulfill(answer))
    try {
      for (const width of [1280, 360]) {
        await p.setViewportSize({ width, height: 900 })
        for (const key of Object.keys(mail)) delete mail[key]
        mail.on = false
        await open("/settings?tab=server")
        await button("Set mail server")
        const save = dialog().getByRole("button", { name: "Save" })
        await dialog().getByLabel("Mail server").fill("smtp.example.test")
        await dialog().getByLabel("User name").fill("boat")
        await dialog().getByLabel("Sender").fill("boat@example.test")
        expect(await save.isDisabled(), "a new server is saved without its password")
        await dialog().getByLabel("Password").fill("not-a-real-password")
        expect(await fits(), `the form is wider than ${width}`)
        await shot(`mail-form-${width}`)
        const [put] = await Promise.all([sent("PUT"), save.click()])
        await dialog().waitFor({ state: "detached" })
        const body = put.postDataJSON()
        expect(body.port === 587 && body.password === "not-a-real-password", `port ${body.port}`)
        Object.assign(mail, before)
        await open("/settings?tab=server")
        await main().getByText("smtp.example.test, port 587").waitFor()
        await button("Send test mail")
        await main().getByText("The mail server took a test mail to root@example.test.").waitFor()
        answer = {
          status: 409,
          json: {
            error: { code: "mail_test_failed", message: "Mail server refused the sign-in: 535 Bad credentials" },
          },
        }
        await button("Send test mail")
        await main().getByText("535 Bad credentials").waitFor()
        answer = { json: { data: { sent_to: "root@example.test" } } }
        // The saved password stays only with the host it was entered for.
        await menu("Change")
        expect(await dialog().getByRole("button", { name: "Save" }).isEnabled(), "a change needs the password again")
        await dialog().getByLabel("Mail server").fill("smtp.other.test")
        expect(
          await dialog().getByRole("button", { name: "Save" }).isDisabled(),
          "another host gets the saved password",
        )
        await dialog().getByRole("button", { name: "Cancel" }).click()
        await dialog().waitFor({ state: "detached" })
        mail.password_lost = true
        await open("/settings?tab=server")
        await button("Enter password")
        expect(await dialog().getByRole("button", { name: "Save" }).isDisabled(), "a lost password is kept")
        await dialog().getByRole("button", { name: "Cancel" }).click()
        await dialog().waitFor({ state: "detached" })
        await shot(`mail-password-lost-${width}`)
        delete mail.password_lost
        await open("/settings?tab=server")
        await menu("Remove")
        await Promise.all([sent("DELETE"), dialog().getByRole("button", { name: "Remove" }).click()])
        await dialog().waitFor({ state: "detached" })
        const said = await main()
          .getByRole("heading", { name: "Set during setup" })
          .locator("xpath=ancestor::section[1]")
          .innerText()
        expect(
          said.includes("DNS provider") &&
            /Error tracker[^]*tracker\.example\.test/.test(said) &&
            !/PAPERBOAT_|Error reports|token|channel/i.test(said),
          said.replaceAll("\n", " | "),
        )
        expect(await fits(), `the page is wider than ${width}`)
        const cut = await main()
          .locator("dl dt span")
          .evaluateAll((all) =>
            all.filter((el) => el.scrollWidth > el.clientWidth && el.clientWidth).map((el) => el.textContent),
          )
        expect(cut.length === 0, `cut at ${width}: ${cut}`)
        await shot(`server-${width}`)
        await main()
          .getByRole("heading", { name: "Set during setup" })
          .evaluate((el) => el.scrollIntoView())
        await shot(`setup-${width}`)
      }
      await main().getByRole("button", { name: "Domain, PAPERBOAT_DOMAIN" }).click()
      await p.getByText("PAPERBOAT_DOMAIN", { exact: true }).waitFor()
      await p.getByText("Names and certificates are made from it.").waitFor()
      await shot("setup-reason")
    } finally {
      Object.assign(mail, before)
      await p.unroute("**/v1/admin/settings/mail/test")
      await p.setViewportSize({ width: 1440, height: 1000 })
    }
  })
  await step("the links are changed together, and only to https addresses", async () => {
    try {
      for (const width of [1280, 360]) {
        await p.setViewportSize({ width, height: 900 })
        await open("/settings?tab=server")
        await main().getByText("help@example.test").waitFor()
        await main()
          .getByRole("heading", { name: "Links" })
          .locator("xpath=ancestor::section[1]")
          .getByRole("button", { name: "Change" })
          .click()
        await dialog().waitFor()
        const save = dialog().getByRole("button", { name: "Save" })
        await dialog().getByLabel("Status page").fill("http://status.example.test")
        expect(await save.isDisabled(), "a link without https is saved")
        await dialog().getByLabel("Status page").fill("https://status.example.test")
        await shot(`links-${width}`)
        const [put] = await Promise.all([
          p.waitForRequest((r) => r.method() === "PUT" && r.url().endsWith("/v1/admin/settings/links")),
          save.click(),
        ])
        const body = put.postDataJSON()
        expect(
          body.support_email === "help@example.test" && body.status_url === "https://status.example.test",
          JSON.stringify(body),
        )
        await dialog().waitFor({ state: "detached" })
      }
    } finally {
      await p.setViewportSize({ width: 1440, height: 1000 })
    }
  })
  await step("the numbers come from this server until a PostHog is connected", async () => {
    const saved = selfhostReads["/v1/admin/settings/analytics"]
    const before = structuredClone(saved)
    const block = main().getByRole("heading", { name: "Analytics", exact: true }).locator("xpath=ancestor::section[1]")
    try {
      for (const [state, says, action] of [
        ["own", "This server", "Connect PostHog"],
        ["posthog", "https://eu.posthog.com, project 12345", "Analytics actions"],
      ]) {
        if (state === "own") for (const key of Object.keys(saved)) saved[key] = ""
        else Object.assign(saved, before)
        await open("/settings?tab=server")
        await block.getByText(says, { exact: true }).waitFor()
        await block.getByRole("button", { name: action }).waitFor()
        await block.scrollIntoViewIfNeeded()
        await shot(`analytics-block-${state}`)
      }
      await block.getByRole("button", { name: "Analytics actions" }).click()
      await p.getByRole("menuitem", { name: "Remove" }).click()
      await dialog().getByText("The days PostHog was connected can show lower numbers.").waitFor()
      await shot("analytics-remove")
      await p.keyboard.press("Escape")
      await dialog().waitFor({ state: "detached" })
    } finally {
      Object.assign(saved, before)
    }
  })
  await step("PostHog keeps its key only while its address stays", async () => {
    try {
      for (const width of [1280, 360]) {
        await p.setViewportSize({ width, height: 900 })
        await open("/settings?tab=server")
        await main().getByText("https://eu.posthog.com, project 12345").waitFor()
        await main().getByRole("button", { name: "Analytics actions" }).click()
        await p.getByRole("menuitem", { name: "Change" }).click()
        await dialog().waitFor()
        const save = dialog().getByRole("button", { name: "Save" })
        await dialog().getByLabel("Numbers come from").fill("https://other.example.test")
        expect(await save.isDisabled(), "another PostHog is saved without its key")
        await dialog().getByLabel("Numbers come from").fill("https://eu.posthog.com")
        await dialog().getByLabel("Project ID").fill("777")
        await shot(`analytics-${width}`)
        const [put] = await Promise.all([
          p.waitForRequest((r) => r.method() === "PUT" && r.url().endsWith("/v1/admin/settings/analytics")),
          save.click(),
        ])
        const body = put.postDataJSON()
        expect(body.project_id === "777" && body.personal_key === "", JSON.stringify(body))
        await dialog().waitFor({ state: "detached" })
      }
    } finally {
      await p.setViewportSize({ width: 1440, height: 1000 })
    }
  })
  await step("another file storage says what stays in the old one before it is changed", async () => {
    let asked = 0
    const left = "2,310 recordings and 12 waiting files are in the old storage."
    await p.route("**/v1/admin/settings/storage", (route) =>
      route.request().method() === "PUT" && ++asked % 2 === 1
        ? route.fulfill({
            status: 409,
            json: {
              error: {
                code: "storage_files_left",
                message: `${left} Copy them to the new one first, or they can't be opened.`,
              },
            },
          })
        : route.fallback(),
    )
    const sent = () => p.waitForRequest((r) => r.method() === "PUT" && r.url().endsWith("/v1/admin/settings/storage"))
    try {
      for (const width of [1280, 360]) {
        await p.setViewportSize({ width, height: 900 })
        await open("/settings?tab=server")
        await main().getByText("boat-files").waitFor()
        await main()
          .getByRole("heading", { name: "File storage" })
          .locator("xpath=ancestor::section[1]")
          .getByRole("button", { name: "Change" })
          .click()
        await dialog().waitFor()
        const save = dialog().getByRole("button", { name: "Save" })
        expect(await save.isEnabled(), "a change needs the secret key again")
        await dialog().getByLabel("Endpoint").fill("https://s3.other.example.test")
        expect(await save.isDisabled(), "another storage gets the saved key")
        await dialog().getByLabel("Secret access key").fill("new-key")
        await shot(`storage-${width}`)
        const [first] = await Promise.all([sent(), save.click()])
        expect(first.postDataJSON().leave_files === false, "files are left without a question")
        await dialog().getByText(left).waitFor()
        await shot(`storage-left-${width}`)
        const [second] = await Promise.all([sent(), dialog().getByRole("button", { name: "Change storage" }).click()])
        const body = second.postDataJSON()
        expect(
          body.leave_files === true && body.endpoint === "https://s3.other.example.test" && body.place === "s3",
          "the confirmed change is another one",
        )
        await dialog().waitFor({ state: "detached" })
      }
    } finally {
      await p.unroute("**/v1/admin/settings/storage")
      await p.setViewportSize({ width: 1440, height: 1000 })
    }
  })
  await step("fewer days for the backups are saved only with the word that older ones go", async () => {
    try {
      for (const width of [1280, 360]) {
        await p.setViewportSize({ width, height: 900 })
        await open("/settings?tab=server")
        await main().getByText("Every day at 01:00").waitFor()
        await main()
          .getByRole("heading", { name: "Backups" })
          .locator("xpath=ancestor::section[1]")
          .getByRole("button", { name: "Change" })
          .click()
        await dialog().waitFor()
        const save = dialog().getByRole("button", { name: "Save" })
        await dialog().getByLabel("Days kept").fill("7")
        expect(await save.isDisabled(), "backups are deleted without a word")
        await dialog().getByRole("checkbox", { name: "Delete older backups for good" }).click()
        await dialog().getByRole("checkbox", { name: "Also save every change in between" }).click()
        await shot(`backups-${width}`)
        const [put] = await Promise.all([
          p.waitForRequest((r) => r.method() === "PUT" && r.url().endsWith("/v1/admin/settings/backups")),
          save.click(),
        ])
        const body = put.postDataJSON()
        expect(
          body.schedule === "0 1 * * *" && body.any_second && body.keep_days === 7 && body.delete_older === true,
          JSON.stringify(body),
        )
        await dialog().waitFor({ state: "detached" })
      }
    } finally {
      await p.setViewportSize({ width: 1440, height: 1000 })
    }
  })
  await step("a shorter time for the logs is saved only with the word that older entries go", async () => {
    try {
      for (const width of [1280, 360]) {
        await p.setViewportSize({ width, height: 900 })
        await open("/settings?tab=server")
        await main().getByText("Kept for 365 days").waitFor()
        await main()
          .getByRole("heading", { name: "Logs" })
          .locator("xpath=ancestor::section[1]")
          .getByRole("button", { name: "Change" })
          .click()
        await dialog().waitFor()
        const save = dialog().getByRole("button", { name: "Save" })
        await dialog().getByLabel("Network log, days").fill("366")
        expect(await save.isDisabled(), "a network log longer than the audit log is saved")
        await dialog().getByLabel("Network log, days").fill("30")
        expect(await save.isDisabled(), "entries are deleted without a word")
        await dialog().getByRole("checkbox", { name: "Delete older entries for good" }).click()
        await shot(`log-days-${width}`)
        const [put] = await Promise.all([
          p.waitForRequest((r) => r.method() === "PUT" && r.url().endsWith("/v1/admin/settings/logs")),
          save.click(),
        ])
        const body = put.postDataJSON()
        expect(body.audit_days === 365 && body.network_days === 30 && body.delete_older === true, JSON.stringify(body))
        await dialog().waitFor({ state: "detached" })
      }
    } finally {
      await p.setViewportSize({ width: 1440, height: 1000 })
    }
  })
  await step(
    "without a mail server the problems lead to its settings, and an unknown one promises no mail",
    async () => {
      const problems = selfhostReads["/v1/admin/problems"]
      const status = {
        observed_at: new Date().toISOString(),
        readiness: "unavailable",
        configuration: { mail_mode: "unknown" },
      }
      problems.mail = false
      try {
        await open("/overview?tab=problems")
        await main().locator("a", { hasText: "Set mail server" }).click()
        await main().getByText("smtp.example.test, port 587").waitFor()
        await p.route("**/v1/admin/status", (route) => route.fulfill({ json: { data: status } }))
        await open("/users")
        await inMenu("aiko.tanabe", "Ban")
        await dialog().getByText("cannot tell right now whether it sends mail").waitFor()
        expect((await dialog().locator("[data-mail-preview]").count()) === 0, "a mail is promised")
      } finally {
        problems.mail = true
        await p.unroute("**/v1/admin/status")
      }
    },
  )
  await step("a GitHub App is made on GitHub and comes back to its section", async () => {
    await p.route("**/v1/admin/settings/github/setups", (route) =>
      route.fulfill({
        json: { data: { url: "https://github.example.test/settings/apps/new?state=s1", manifest: '{"public":true}' } },
      }),
    )
    let posted
    await p.context().route("https://github.example.test/**", (route) => {
      posted = route.request().postData()
      return route.fulfill({ contentType: "text/html", body: "<h1>GitHub</h1>" })
    })
    await open("/settings?tab=github")
    await p.getByRole("button", { name: "Make GitHub App" }).click()
    await p.getByRole("heading", { name: "GitHub", exact: true }).waitFor()
    expect(new URLSearchParams(posted).get("manifest") === '{"public":true}', `posted ${posted}`)
    await p.goto(new URL("/settings/github?code=c1&state=s1", ORIGIN).href)
    await p.getByRole("button", { name: "Make GitHub App" }).waitFor()
    expect(
      sentLast().path === "/v1/admin/settings/github/app" &&
        sentLast().body.code === "c1" &&
        sentLast().body.state === "s1",
      JSON.stringify(sentLast()),
    )
    await p.goto(new URL("/settings/github", ORIGIN).href)
    await p.getByRole("button", { name: "Back to settings" }).waitFor()
    await p.unroute("**/v1/admin/settings/github/setups")
  })
  await step("a new announcement keeps its dialog when the place changes", async () => {
    await open("/announcements")
    await p.getByRole("button", { name: "New announcement" }).click()
    const box = await dialog().elementHandle()
    await dialog()
      .getByRole("button", { name: /^Where: / })
      .click()
    expect((await p.getByRole("menuitemradio", { name: "By mail" }).count()) === 0, "mail is offered")
    await p.getByRole("menuitemradio", { name: "Above every page" }).click()
    expect(await box.evaluate((el) => el.isConnected), "the dialog was replaced")
    await p.keyboard.press("Escape")
    await p.getByRole("button", { name: "Filter" }).click()
    await p.getByRole("menuitem", { name: "State" }).hover()
    await p.getByRole("menuitemradio", { name: "Shown now" }).waitFor()
    expect((await p.getByRole("menuitemradio", { name: "Sent" }).count()) === 0, "Sent is offered")
    await p.keyboard.press("Escape")
    if (await p.getByRole("menuitem", { name: "State" }).isVisible()) await p.keyboard.press("Escape")
  })
  await step("a server without billing never speaks of plans", async () => {
    const banned = [/\b(billing|upgrade[ds]?|included|invoices?|seats?|stripe|plans?)\b/i, /\b(Pro|Free)\b/]
    const found = []
    const read = async (where) => {
      for (const line of (await p.locator("body").innerText()).split("\n"))
        if (banned.some((word) => word.test(line))) found.push(`${where}: ${line.trim().slice(0, 80)}`)
    }
    const pages = [
      "/overview",
      "/overview?tab=problems",
      "/users",
      "/users/usr_1000",
      "/users/usr_1000?tab=machines",
      "/users/usr_1000?tab=tunnels",
      "/users/usr_1000?tab=sign-ins",
      "/teams",
      "/teams/team_200",
      "/teams/team_200?tab=members",
      "/errors",
      "/machines",
      "/abuse",
      "/regions",
      "/regions/fra",
      "/settings?tab=updates",
      "/servers",
      "/announcements",
      "/audit",
      "/settings?tab=sign-in",
      "/settings?tab=github",
      "/settings?tab=server",
      "/settings?tab=domains",
      "/settings?tab=me",
      "/settings?tab=emergency",
    ]
    for (const path of pages) {
      await open(path)
      await read(path)
      // Every label of a details list is one line high, wide and on a phone.
      for (const width of [390, 1440]) {
        await p.setViewportSize({ width, height: 1000 })
        const tall = await p.evaluate(() =>
          [...document.querySelectorAll("dl dt")]
            .filter(
              (dt) =>
                dt.offsetParent &&
                dt.getBoundingClientRect().height > 1.6 * parseFloat(getComputedStyle(dt).lineHeight),
            )
            .map((dt) => dt.textContent),
        )
        found.push(...tall.map((label) => `${path}: label "${label}" wraps at ${width}`))
      }
    }
    for (const [path, name] of [
      ["/users", "Invite person"],
      ["/teams", "Create team"],
      ["/servers", "Add server"],
      ["/settings?tab=sign-in", "Add provider"],
      ["/settings?tab=domains", "Add domain"],
      ["/announcements", "New announcement"],
    ]) {
      await open(path)
      await button(name)
      await dialog().waitFor()
      await read(name)
    }
    for (const typed of ["", "bill", "plan", "money"]) {
      await open("/users")
      await searchKey()
      await dialog().waitFor()
      await p.keyboard.type(typed)
      await read(`command palette "${typed}"`)
    }
    expect(found.length === 0, found.slice(0, 6).join(" | "))
  })
  await step("what opens later is there before it is opened, and a missing file reloads the page", async () => {
    const files = /\/_next\/static\/.*\.js/
    await open("/users")
    await p.waitForTimeout(3000)
    await p.route(files, (route) => route.abort())
    await searchKey()
    await dialog().waitFor()
    await p.keyboard.press("Escape")
    await dialog().waitFor({ state: "detached" })
    await button("Invite person")
    await dialog().getByRole("heading", { name: "Invite" }).waitFor()
    // The second factor's step is the part that is fetched only when it is reached.
    p = await signedIn()
    await p.goto(`${ORIGIN}/login`)
    await p.getByLabel("Email").fill("root@example.test")
    await p.getByLabel("Password").fill("correct horse battery")
    await p.waitForTimeout(1000)
    let gone = true
    await p.route(files, (route) => (gone ? route.abort() : route.continue()))
    p.on("request", (request) => request.isNavigationRequest() && (gone = false))
    await p.getByRole("button", { name: "Sign in", exact: true }).click()
    await p.getByLabel("6-digit code").waitFor()
    expect(!gone, "the page was not loaded again")
  })
  await step(
    "a new build reloads on navigation and idle return, never in a circle or with an open unsaved dialog",
    async () => {
      const tab = await signedIn("admin-selfhost")
      let overrideBuild = null
      let initialBuild = ""
      let docNavs = []
      await tab.route("**/api/v1/**", async (route) => {
        const response = await route.fetch()
        const headers = { ...response.headers() }
        if (!overrideBuild) {
          if (headers["x-paperboat-build"]) initialBuild = headers["x-paperboat-build"]
          return route.fulfill({ response })
        }
        headers["x-paperboat-build"] = overrideBuild
        return route.fulfill({ response, headers })
      })
      tab.on("request", (request) => {
        if (request.isNavigationRequest()) docNavs.push(new URL(request.url()).pathname)
      })
      try {
        await tab.goto(`${ORIGIN}/users`)
        await tab.locator("main main").waitFor()
        await tab.waitForFunction(() => !document.querySelector('[data-state="loading"], main [data-slot="skeleton"]'))
        expect(Boolean(initialBuild), "x-paperboat-build header missing on /api/v1/*")

        // Receive a newer build on an ordinary API response, then click a sidebar link: full page load.
        overrideBuild = "new-build-check"
        const sawNew = tab.waitForResponse(
          (r) => r.url().includes("/api/v1/") && r.headers()["x-paperboat-build"] === "new-build-check",
        )
        await tab.getByPlaceholder("Search by name or email").fill("ada")
        await sawNew
        await tab.waitForTimeout(100)
        docNavs = []
        await Promise.all([tab.waitForURL(/\/teams/), tab.getByRole("link", { name: "Teams", exact: true }).click()])
        await tab.waitForFunction(() => !document.querySelector('[data-state="loading"], main [data-slot="skeleton"]'))
        expect(docNavs.includes("/teams"), `expected full load for /teams, got: ${docNavs.join(", ") || "none"}`)

        // Same target build still returned: coming back to the tab must not reload in a circle.
        docNavs = []
        await tab.evaluate(() => document.dispatchEvent(new Event("visibilitychange")))
        await tab.waitForTimeout(500)
        expect(docNavs.length === 0, `unexpected repeat reload: ${docNavs.join(", ")}`)

        // A newer build while a dialog has unsaved input waits until the dialog closes.
        overrideBuild = "newer-build-check"
        const sawNewer = tab.waitForResponse(
          (r) => r.url().includes("/api/v1/") && r.headers()["x-paperboat-build"] === "newer-build-check",
        )
        await tab.goto(`${ORIGIN}/users`)
        await tab.locator("main main").waitFor()
        await tab.waitForFunction(() => !document.querySelector('[data-state="loading"], main [data-slot="skeleton"]'))
        await sawNewer
        await tab.getByRole("button", { name: "Invite person", exact: true }).first().click()
        const invite = tab.getByRole("dialog").last()
        await invite.waitFor()
        await invite.locator("input").first().fill("unsaved@example.test")
        await tab.waitForTimeout(100)
        docNavs = []
        await tab.evaluate(() => document.dispatchEvent(new Event("visibilitychange")))
        await tab.waitForTimeout(500)
        expect(docNavs.length === 0, `reloaded with unsaved dialog input: ${docNavs.join(", ")}`)

        await tab.keyboard.press("Escape")
        await invite.waitFor({ state: "detached" })
        const reloaded = tab.waitForRequest((request) => request.isNavigationRequest())
        await tab.evaluate(() => document.dispatchEvent(new Event("visibilitychange")))
        await reloaded
      } finally {
        await tab.context().close()
      }
    },
  )
  await step("no page threw, and none asked another origin", async () =>
    expect(noise.length === 0, noise.slice(0, 3).join(" | ")),
  )
} catch (error) {
  results.push([false, `the check stopped: ${String(error.message ?? error).split("\n")[0]}`])
} finally {
  await browser?.close()
  app?.kill()
  fixture.close()
}
for (const [ok, name] of results) console.log(`${ok ? "PASS" : "FAIL"}  ${name}`)
const failed = results.filter(([ok]) => !ok).length
console.log(`${results.length - failed}/${results.length} passed`)
process.exit(failed || results.length === 0 ? 1 : 0)
