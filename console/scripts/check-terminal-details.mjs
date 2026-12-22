// The Terminals list against scripts/pages-stub.mjs (its header says how to start the stub and the console), with the
// machines answered by scripts/machine-stub.mjs: rows show at once from the server, what each terminal shows and whether
// it is in use come from the machines over the encrypted channel, nothing moves when they arrive, and the server is
// never sent and never sends any of it.
//   ORIGIN=http://127.0.0.1:3171 PW_CHROMIUM=<chromium> [PW_MODULE=<playwright-core index.mjs>] [OUT=<dir for pictures>] \
//     node scripts/check-terminal-details.mjs
import { mkdirSync } from "node:fs"
import { stubMachines } from "./machine-stub.mjs"
const { chromium } = await import(process.env.PW_MODULE ?? "playwright-core")
const origin = process.env.ORIGIN ?? "http://127.0.0.1:3171"
const out = process.env.OUT
if (out) mkdirSync(out, { recursive: true })
const person = (account_id, role) => ({ attachment_id: `at_${account_id}`, account_id, client_id: "c", role, connected_at: new Date().toISOString() })
const terminals = {
  m1: { term_1: { title: "vim main.go", current_directory: "/home/ana/src/api", foreground_process: "vim", participants: [person("usr_1", "owner")] } },
  m3: { term_2: { title: "", current_directory: "/var/log", foreground_process: "tail", participants: [] } },
}
const secrets = ["vim main.go", "/home/ana/src/api", "/var/log", "tail"]
let failed = 0
const check = (step, ok, detail = "") => {
  if (!ok) failed++
  console.log(`${ok ? "PASS" : "FAIL"}  ${step}${ok || !detail ? "" : `  (${detail})`}`)
}

const browser = await chromium.launch({ executablePath: process.env.PW_CHROMIUM })
for (const [name, options] of [["desktop", { viewport: { width: 1280, height: 800 } }], ["phone", { viewport: { width: 390, height: 800 }, hasTouch: true, isMobile: true }]]) {
  const context = await browser.newContext(options)
  context.setDefaultTimeout(15_000)
  await context.addCookies(Object.entries({ "pb-dev-session": "rows", "pb-workspace": "personal" }).map(([key, value]) => ({ name: key, value, url: origin })))
  await stubMachines(context, { terminals, delay: 700 })
  const page = await context.newPage()
  const traffic = []
  page.on("request", (request) => request.url().includes("/api/v1/") && traffic.push(`${request.url()} ${request.postData() ?? ""}`))
  page.on("response", async (response) => {
    if (response.url().includes("/api/v1/") || response.request().resourceType() === "document") traffic.push(await response.text().catch(() => ""))
  })
  await page.goto(`${origin}/terminals`)
  const row = (text) => page.locator("tr", { hasText: text }).first()
  const boxes = async () => JSON.stringify(await page.locator("table tr, table td").evaluateAll((all) => all.map((one) => { const { x, y, width, height } = one.getBoundingClientRect(); return [x, y, width, height].map(Math.round) })))
  await row("api server").waitFor()
  check(`${name}: the rows are there before the machines answer`, !(await row("api server").innerText()).match(/in use|vim/i))
  const before = await boxes()
  if (out) await page.screenshot({ path: `${out}/${name}-before.png` })
  await row("api server").getByText(/^In use$|· in use$/).first().waitFor()
  await row("deploy logs").getByText(/^Idle$|· idle$/).first().waitFor()
  if (name === "desktop") {
    check("desktop: title and folder come from the machine", /vim main\.go/.test(await row("api server").innerText()) && /\/home\/ana\/src\/api/.test(await row("api server").innerText()))
    await row("pairing with Ben").getByText("Running").waitFor() // m2 answers nothing about it
  }
  const after = await boxes()
  check(`${name}: nothing moved when the answers came`, before === after)
  if (out) await page.screenshot({ path: `${out}/${name}-after.png` })
  const heard = secrets.filter((secret) => traffic.some((one) => one.includes(secret)))
  check(`${name}: the server neither got nor sent any of it`, heard.length === 0, heard.join(", "))
  await context.close()
}
await browser.close()
process.exit(failed ? 1 : 0)
