// Browser check of a workspace's own domain for private access, against tools/network-stub.mjs (it starts the stub and the
// console itself): adding one asks what it is for, its records are named relative to the DNS zone, and once DNS leads there
// machines and services are shown under it first, except a machine whose name has a DNS record of its own.
//   PW_CHROMIUM=<chrome> [PW_MODULE=<playwright-core index.mjs>] [SHOTS=<dir>] node tools/check-private-domain.mjs
// SHOTS writes <step>-{desktop,phone}.png. Exits 1 when a step fails.
import { startNetworkStub } from "./network-stub.mjs"

const playwright = await import(process.env.PW_MODULE ?? "playwright-core")
const chromium = playwright.chromium ?? playwright.default.chromium
const { origin, state, stop } = await startNetworkStub()
const own = "home.example.net"
const theirs = "boats.example.test"
let failed = 0
const log = (step, ok, detail = "") => {
  if (!ok) failed++
  console.log(
    `${ok ? "PASS" : "FAIL"}  ${step}${!ok && detail ? `  (${detail.replace(/\s+/g, " ").slice(0, 400)})` : ""}`,
  )
}
const browser = await chromium.launch(process.env.PW_CHROMIUM ? { executablePath: process.env.PW_CHROMIUM } : {})
try {
  for (const [name, width] of [
    ["desktop", 1440],
    ["phone", 390],
  ]) {
    state.own = null
    const context = await browser.newContext({ viewport: { width, height: 900 }, deviceScaleFactor: 2 })
    await context.addCookies(
      ["pb-dev-session=stub", "pb-workspace=personal"].map((c) => ({
        name: c.split("=")[0],
        value: c.split("=")[1],
        url: origin,
      })),
    )
    // The names are examples: no DNS server is asked about them.
    await context.route("**/api/dns-zone?**", (route) => route.fulfill({ json: { data: { zone: "example.net" } } }))
    const page = await context.newPage()
    page.setDefaultTimeout(60_000)
    page.on("pageerror", (error) => log(`${name}: no error on the page`, false, error.message))
    const seen = (text) =>
      page
        .getByText(text)
        .first()
        .waitFor({ timeout: 20_000 })
        .then(
          () => true,
          () => false,
        )
    const body = () => page.locator("body").innerText()
    const shot = async (step) => {
      const wide = await page.evaluate(
        () => document.documentElement.scrollWidth - document.documentElement.clientWidth,
      )
      log(`${name}: ${step} fits the width`, wide <= 0, `${wide}px`)
      await page.waitForTimeout(400)
      if (process.env.SHOTS) await page.screenshot({ path: `${process.env.SHOTS}/${step}-${name}.png` })
    }
    const goto = (path) => page.goto(origin + path, { waitUntil: "networkidle", timeout: 180_000 })

    await goto("/network/domains")
    await page.getByRole("button", { name: "Add domain", exact: true }).click()
    const dialog = page.getByRole("dialog")
    await dialog.waitFor()
    await shot("add-tunnels")
    await dialog.getByRole("button", { name: "Private access" }).click()
    log(
      `${name}: a subdomain is suggested`,
      (await dialog.locator("#domain-name").getAttribute("placeholder")) === "home.example.com",
    )
    await dialog.locator("#domain-name").fill(own)
    log(
      `${name}: the dialog shows the name a machine gets`,
      (await dialog.innerText()).includes(`homelab.${own}`),
      await dialog.innerText(),
    )
    await shot("add-private")
    await dialog.getByRole("button", { name: "Add domain", exact: true }).click()
    const panel = page.locator("[data-slot=sheet-content]")
    await panel.waitFor()
    await seen("*.home")
    let text = await panel.innerText()
    log(
      `${name}: the two records are named relative to the zone`,
      (await panel.locator("[data-dns-record]").count()) === 2 &&
        /_paperboat\.home\n/.test(text) &&
        /\*\.home\n/.test(text) &&
        text.includes("127.100.0.1"),
      text,
    )
    log(
      `${name}: a private domain has no certificate of ours`,
      !/^Certificate$/m.test(text) && !/^Used by$/m.test(text),
      text,
    )
    await shot("records-waiting")

    // Names stay as they are until DNS leads there. The list has no addresses at a phone's width: a machine's page does.
    const [homelab, victus] = name === "desktop" ? ["/", "/"] : ["/machines/m1", "/machines/m2"]
    await goto(homelab)
    log(
      `${name}: machines keep their Paperboat name while DNS is missing`,
      (await seen(`homelab.${theirs}`)) && !(await body()).includes(own),
    )

    state.own.ready = true
    await goto("/network/domains")
    log(
      `${name}: the list says Private and Works`,
      (await seen(own)) && (await page.locator('[aria-label="Works"]').count()) > 0,
      await body(),
    )
    await shot("list")
    await page.getByRole("button", { name: own, exact: true }).click()
    await panel.waitFor()
    await shot("records-ready")

    await goto(homelab)
    log(`${name}: a machine is shown under the own domain`, await seen(`homelab.${own}`), await body())
    await goto(victus)
    log(
      `${name}: a machine whose name has its own DNS record keeps the Paperboat name`,
      (await seen(`victus.${theirs}`)) && !(await body()).includes(`victus.${own}`),
    )
    if (name === "desktop") await shot("machines")
    await goto("/machines/m1")
    await page
      .getByRole("button", { name: `homelab.${own}` })
      .last()
      .click()
    log(`${name}: a machine's page lists both addresses`, await seen(`homelab.${theirs}`))
    await shot("machine")
    await goto("/?tab=services")
    // On a phone the address stands in the panel, below.
    if (name === "desktop") log("desktop: a service is shown under the own domain", await seen(`nas.homelab.${own}`))
    await page.getByRole("button", { name: "nas", exact: true }).click()
    await panel.waitFor()
    await seen(`https://nas.homelab.${theirs}`)
    text = await panel.innerText()
    log(
      `${name}: the service's panel has both browser addresses, the own first`,
      text.indexOf(`https://nas.homelab.${own}`) >= 0 &&
        text.indexOf(`https://nas.homelab.${own}`) < text.indexOf(`https://nas.homelab.${theirs}`),
      text,
    )
    await shot("service")

    await goto("/network/domains")
    await page.getByRole("button", { name: own, exact: true }).click()
    await panel.getByRole("button", { name: "Remove", exact: true }).click()
    await page.getByRole("alertdialog").waitFor()
    await shot("remove")
    await page.getByRole("alertdialog").getByRole("button", { name: "Remove domain" }).click()
    await goto(homelab)
    log(
      `${name}: once removed, only Paperboat names are shown`,
      (await seen(`homelab.${theirs}`)) && !(await body()).includes(own),
    )
    await context.close()
  }
} finally {
  await browser.close()
  stop()
}
console.log(failed ? `${failed} failed` : "all passed")
process.exit(failed ? 1 : 0)
