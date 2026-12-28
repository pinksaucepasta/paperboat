// The Terminals list, and the file names of a teammate's send, against scripts/pages-stub.mjs (its header says how to start the stub and the console), with the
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
const person = (account_id, role) => ({
  attachment_id: `at_${account_id}`,
  account_id,
  client_id: "c",
  role,
  connected_at: new Date().toISOString(),
})
const terminals = {
  m1: {
    term_1: {
      title: "vim main.go",
      current_directory: "/home/ana/src/api",
      foreground_process: "vim",
      participants: [person("acc_0", "owner")],
    },
  },
  "machine_8fe5aebf-a265-406e-99a5-5d6aed3ef272": {
    term_2: { title: "", current_directory: "/var/log", foreground_process: "journalctl", participants: [] },
  },
}
const secrets = ["vim main.go", "/home/ana/src/api", "/var/log", "journalctl"]
let failed = 0
const check = (step, ok, detail = "") => {
  if (!ok) failed++
  console.log(`${ok ? "PASS" : "FAIL"}  ${step}${ok || !detail ? "" : `  (${detail})`}`)
}

const browser = await chromium.launch({ executablePath: process.env.PW_CHROMIUM })
for (const [name, options] of [
  ["desktop", { viewport: { width: 1280, height: 800 } }],
  ["phone", { viewport: { width: 390, height: 800 }, hasTouch: true, isMobile: true }],
]) {
  const context = await browser.newContext(options)
  context.setDefaultTimeout(15_000)
  await context.addCookies(
    Object.entries({ "pb-dev-session": "rows", "pb-workspace": "acme" }).map(([key, value]) => ({
      name: key,
      value,
      url: origin,
    })),
  )
  await stubMachines(context, {
    terminals,
    sends: {
      request_1: [
        { basename: "plan.pdf", size: 1000, sha256: "a" },
        { basename: "salaries.xlsx", size: 1048, sha256: "b" },
      ],
    },
    delay: 700,
  })
  const answer = (path, data) =>
    context.route(path, (route) => route.fulfill({ contentType: "application/json", body: JSON.stringify({ data }) }))
  const sealed = { request_id: "request_1", manifest_digest: "d", sealed_manifest: "c2VhbGVk" }
  await answer("**/api/v1/team-inbox/requests?*", {
    items: [
      {
        ...sealed,
        stored: false,
        stored_uploaded: false,
        team_id: "team_1",
        sender_account: "acc_1",
        recipient_account: "acc_0",
        source_machine_id: "m9",
        source_machine_name: "bens-laptop",
        destination_machine_id: "m1",
        destination_machine_name: "build",
        batch_id: "b",
        file_count: 2,
        total_bytes: 2048,
        committed_bytes: 0,
        status: "pending",
        decision_generation: 1,
        expires_at: new Date(Date.now() + 600_000).toISOString(),
      },
    ],
    total: 1,
    pagination: { limit: 50, offset: 0, total: 1, next_offset: null },
  })
  await answer("**/api/v1/team-inbox/files*", {
    grants: [
      {
        machine_id: "m1",
        lists: [{ ...sealed, sealed_key: "a2V5", writer_public: "dw==" }],
        credential: "grant m1",
        expires_at: new Date(Date.now() + 60_000).toISOString(),
        environment_id: "env_1",
        machine_generation: 1,
        access_session_id: "access_1",
      },
    ],
  })
  const page = await context.newPage()
  const traffic = []
  page.on(
    "request",
    (request) => request.url().includes("/api/v1/") && traffic.push(`${request.url()} ${request.postData() ?? ""}`),
  )
  page.on("response", async (response) => {
    if (response.url().includes("/api/v1/") || response.request().resourceType() === "document")
      traffic.push(await response.text().catch(() => ""))
  })
  await page.goto(`${origin}/terminals`)
  const row = (text) => page.locator("tr", { hasText: text }).first()
  const boxes = async () =>
    JSON.stringify(
      await page.locator("table tr, table td").evaluateAll((all) =>
        all.map((one) => {
          const { x, y, width, height } = one.getBoundingClientRect()
          return [x, y, width, height].map(Math.round)
        }),
      ),
    )
  await row("api server").waitFor()
  check(
    `${name}: the rows are there before the machines answer`,
    !(await row("api server").innerText()).match(/in use|vim/i),
  )
  check(
    `${name}: the server's in-use dot is there before the machine answers`,
    (await row("api server").locator('[aria-label="In use"]').count()) > 0,
  )
  const before = await boxes()
  if (out) await page.screenshot({ path: `${out}/${name}-before.png` })
  await row("api server").locator('[aria-label="In use"]').filter({ visible: true }).first().waitFor()
  await row("deploy logs").locator('[aria-label="Idle"]').filter({ visible: true }).first().waitFor()
  if (name === "desktop") {
    check(
      "desktop: title and folder come from the machine, with own name muted beside the title",
      /vim main\.go/.test(await row("api server").innerText()) &&
        /\/home\/ana\/src\/api/.test(await row("api server").innerText()) &&
        (await row("api server").locator("a span").nth(1).innerText()) === "api server",
    )
    await row("pairing with Ben").locator('[aria-label="Running"]').filter({ visible: true }).first().waitFor() // m2 answers nothing about it
  }
  const after = await boxes()
  check(`${name}: nothing moved when the answers came`, before === after)
  if (out) await page.screenshot({ path: `${out}/${name}-after.png` })
  const heard = secrets.filter((secret) => traffic.some((one) => one.includes(secret)))
  check(`${name}: the server neither got nor sent any of it`, heard.length === 0, heard.join(", "))
  if (name === "desktop") {
    await context.addCookies([{ name: "pb-workspace", value: "personal", url: origin }])
    await page.goto(`${origin}/terminals`)
    await row("api server").waitFor()
    check("desktop: another account's terminal is hidden on Personal", (await row("pairing with Ben").count()) === 0)
  }

  // A teammate's send: the server has the number of files and their size, the receiving machine names them.
  traffic.length = 0
  await page.goto(`${origin}/files`)
  const request = page.locator("div.py-3", { hasText: "From " }).first()
  await request.getByText("2 files").waitFor({ timeout: 75_000 }) // the page came with none; it asks again once a minute
  const height = (await request.boundingBox()).height
  if (out) await page.screenshot({ path: `${out}/${name}-send-before.png` })
  await request.getByText("plan.pdf").waitFor()
  check(
    `${name}: the row of a send keeps its height when the machine names the files`,
    (await request.boundingBox()).height === height && /plan\.pdf and 1 more/.test(await request.innerText()),
  )
  if (out) await page.screenshot({ path: `${out}/${name}-send-after.png` })
  check(`${name}: the server never had the file names`, !traffic.some((one) => /plan\.pdf|salaries\.xlsx/.test(one)))
  await context.close()
}
await browser.close()
process.exit(failed ? 1 : 0)
