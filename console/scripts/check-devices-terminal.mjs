// Machines list and terminal tabs check, against scripts/flow-state-mock.mjs (see check-flow-state.mjs for how to
// start the mock and the console). App machines are rows of the machines list with the actions that apply to them;
// "New terminal" replaces Quick terminal; the terminal page holds terminals as tabs.
//   CONSOLE_ORIGIN=http://127.0.0.1:3101 CHROME=/path/to/chrome [PW_MODULE=.../playwright-core/index.mjs] [SHOTS=/tmp/shots] \
//     node scripts/check-devices-terminal.mjs
const { chromium } = await import(process.env.PW_MODULE ?? "playwright-core")
const origin = process.env.CONSOLE_ORIGIN
if (!origin) throw new Error("CONSOLE_ORIGIN is required")
const shots = process.env.SHOTS ?? "/tmp/devices-terminal"
const { mkdirSync } = await import("node:fs")
mkdirSync(shots, { recursive: true })
const host = new URL(origin).hostname
const steps = []
const pass = (step, ok, detail = "") => steps.push({ step, ok, detail })
const sleep = (ms) => new Promise((r) => setTimeout(r, ms))

const browser = await chromium.launch({ executablePath: process.env.CHROME ?? process.env.PW_CHROMIUM })
for (const [name, viewport] of [
  ["wide", { width: 1440, height: 900 }],
  ["phone", { width: 390, height: 844 }],
]) {
  const context = await browser.newContext({ viewport })
  await context.addCookies([
    { name: "pb-dev-session", value: "flow-test-session", domain: host, path: "/" },
    { name: "pb-workspace", value: "personal", domain: host, path: "/" },
  ])
  const page = await context.newPage()
  const goto = async (path) => {
    await page.goto(origin + path, { waitUntil: "domcontentloaded" })
    await page.waitForLoadState("networkidle").catch(() => {})
    await sleep(1500)
  }
  const visible = (text) => page.getByText(text, { exact: true }).filter({ visible: true })

  // Item 6: one machines list.
  await goto("/")
  pass(
    `${name} / computers and app machines are rows of one list`,
    (await visible("flow-alpha").count()) > 0 &&
      (await visible("Pixel 9").count()) > 0 &&
      (await visible("Spare phone").count()) > 0,
  )
  pass(`${name} / no separate Apps tab`, (await page.getByRole("tab", { name: /^Apps/ }).count()) === 0)
  await page.screenshot({ path: `${shots}/${name}-devices.png` })
  await page.getByRole("button", { name: "Actions for Pixel 9" }).filter({ visible: true }).first().click()
  await sleep(400)
  pass(
    `${name} / an app machine offers Send files, not a terminal`,
    (await page.getByRole("menuitem", { name: /Send files/ }).count()) === 1 &&
      (await page.getByRole("menuitem", { name: /terminal/i }).count()) === 0,
  )
  await page.screenshot({ path: `${shots}/${name}-phone-menu.png` })
  await page.getByRole("menuitem", { name: /Send files/ }).click()
  await sleep(800)
  const send = page.getByRole("dialog")
  pass(
    `${name} / the send dialog has the app machine chosen and names a holding machine`,
    (await send.locator("[data-destination]", { hasText: "Pixel 9" }).count()) === 1 &&
      (await send.getByText("Machine that keeps the files until then").count()) === 1,
  )
  await page.screenshot({ path: `${shots}/${name}-send-to-phone.png` })
  await page.keyboard.press("Escape")
  await sleep(300)
  await page.getByRole("button", { name: "Actions for flow-alpha" }).filter({ visible: true }).first().click()
  await sleep(400)
  pass(
    `${name} / a machine offers New terminal, not Quick terminal`,
    (await page.getByRole("menuitem", { name: "New terminal" }).count()) === 1 &&
      (await page.getByText("Quick terminal").count()) === 0,
  )
  await page.screenshot({ path: `${shots}/${name}-machine-menu.png` })
  await page.keyboard.press("Escape")

  // Item 7: New terminal opens a new browser tab; the terminal page has tabs.
  await goto("/machines/m-alpha")
  pass(
    `${name} / the machine page says New terminal`,
    (await page.getByRole("button", { name: "New terminal" }).filter({ visible: true }).count()) === 1 &&
      (await page.getByText("Quick terminal").count()) === 0,
  )
  const popup = context.waitForEvent("page", { timeout: 5000 }).catch(() => null)
  await page.getByRole("button", { name: "New terminal" }).filter({ visible: true }).first().click()
  const opened = await popup
  pass(
    `${name} / New terminal opens a new browser tab on /terminals/new`,
    Boolean(opened) && new URL(opened.url()).pathname === "/terminals/new",
    opened?.url() ?? "none",
  )
  await opened?.close()

  await goto("/terminals/term-1")
  const tabs = () => page.getByRole("tab").filter({ visible: true })
  pass(`${name} / the terminal page shows one tab`, (await tabs().count()) === 1)
  await page.getByRole("button", { name: "New terminal" }).filter({ visible: true }).first().click()
  await sleep(1500)
  pass(
    `${name} / + adds a tab on the same machine and shows it`,
    (await tabs().count()) === 2 && /^\/terminals\/term-(?!1$)\d+$/.test(new URL(page.url()).pathname),
    page.url(),
  )
  await page.screenshot({ path: `${shots}/${name}-terminal-tabs.png` })
  await tabs().first().click()
  await sleep(500)
  pass(
    `${name} / selecting a tab follows in the address`,
    new URL(page.url()).pathname === "/terminals/term-1",
    page.url(),
  )
  await page
    .getByRole("button", { name: /^Close .* tab$/ })
    .filter({ visible: true })
    .last()
    .click()
  await sleep(500)
  pass(
    `${name} / closing a tab leaves one, shown`,
    (await tabs().count()) === 1 && (await page.getByRole("button", { name: /^Close .* tab$/ }).count()) === 0,
  )
  await context.close()
}
await browser.close()
for (const { step, ok, detail } of steps)
  console.log(`${ok ? "PASS" : "FAIL"}  ${step}${detail && !ok ? `  (${detail})` : ""}`)
process.exit(steps.every((s) => s.ok) ? 0 : 1)
