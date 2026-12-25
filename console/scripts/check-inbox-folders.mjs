// Browser check of folders on the Files page against the stub (scripts/pages-stub.mjs): the row, the tree, a file inside a folder, the
// whole folder, and Share, Send and Delete for several selected rows. Nothing real is read or changed.
//   ORIGIN=<console on the stub> PW_CHROMIUM=<chromium> [PW_MODULE=<playwright-core index.mjs>] [SHOTS=<folder>] node scripts/check-inbox-folders.mjs
import { readFileSync } from "node:fs"
import { stubMachines } from "./machine-stub.mjs"

const { chromium } = await import(process.env.PW_MODULE ?? "playwright-core")
const origin = process.env.ORIGIN ?? "http://127.0.0.1:3171"
const shots = process.env.SHOTS
const browser = await chromium.launch(process.env.PW_CHROMIUM ? { executablePath: process.env.PW_CHROMIUM } : {})
let failed = 0
const pass = (step, ok, detail = "") => {
  if (!ok) failed++
  console.log(`${ok ? "PASS" : "FAIL"}  ${step}${detail ? `  (${detail})` : ""}`)
}
const received_at = new Date(Date.now() - 60_000).toISOString()
const file = (id, name, size) => ({ id, name, size, received_at })
const folder = (id, name, items, tree) => ({ ...file(id, name, 0), folder: true, items, ...(tree && { tree }) })
// No "/": no file's name has one. And no "src", which the folder beside it is found by.
const markup = "<img alt=x onerror=alert(1)>.md"
const inbox = [
  folder("00000000000000d1", "project", 2, {
    "": [folder("00000000000000d2", "src", 2), file("00000000000000f2", markup, 12)],
    src: [folder("00000000000000d3", "deep", 1), file("00000000000000f3", "main.go", 2_100)],
    "src/deep": [file("00000000000000f4", "notes.txt", 5)],
  }),
  folder("00000000000000d5", "empty", 0, { "": [] }),
  file("00000000000000f1", "report.pdf", 4_200_000),
]
const content = { "00000000000000d1/src/deep/notes.txt": "hello", "00000000000000d1": "a tar of the folder" }

const open = async (scheme, width = 1440) => {
  const context = await browser.newContext({ viewport: { width, height: 900 }, colorScheme: scheme })
  await context.addCookies([
    { name: "pb-dev-session", value: "rows", url: origin },
    { name: "pb-workspace", value: "personal", url: origin },
  ])
  await stubMachines(context, { inbox: { m1: inbox }, content })
  const page = await context.newPage()
  const problems = []
  page.on(
    "console",
    (message) =>
      message.type() === "error" && /Content Security Policy/.test(message.text()) && problems.push(message.text()),
  )
  page.on("pageerror", (error) => problems.push(error.message))
  page.setDefaultTimeout(30_000)
  await page.goto(`${origin}/files?machine=m1`, { timeout: 60_000 })
  await page.getByTitle("Open project").waitFor()
  return { page, problems }
}
const shot = (page, name) => shots && page.screenshot({ caret: "initial", path: `${shots}/inbox-${name}.png` })
const flow = async (name, run) => run().catch((error) => pass(name, false, error.message.split("\n")[0]))
const tick = (page, name) => page.getByRole("checkbox", { name: `Select ${name}` }).click()

await Promise.all([
  flow("the tree", async () => {
    const { page, problems } = await open("light")
    const row = page.locator("tbody tr").first()
    const cells = (await row.innerText()).replace(/\s+/g, " ")
    pass("a folder's row has its name, item count and time", /project.*2 items.*ago/.test(cells), cells)
    await shot(page, "list")
    await page.getByTitle("Open project").click()
    const dialog = page.locator("[data-inbox-folder]")
    const item = (name) => dialog.getByRole("treeitem", { name })
    await item(/src/).waitFor()
    pass(
      "a name with HTML in it is text",
      (await item(markup).count()) === 1 && (await dialog.locator("img[alt=x]").count()) === 0,
    )
    pass("nothing nested is there before its folder opens", (await item(/main\.go/).count()) === 0)
    await item(/src/).click()
    await item(/main\.go/).waitFor()
    await item(/deep/).click()
    await item(/notes\.txt/).waitFor()
    const heights = await dialog
      .getByRole("treeitem")
      .evaluateAll((rows) => rows.map((one) => Math.round(one.getBoundingClientRect().height)))
    pass("every row is one line", heights.length === 5 && new Set(heights).size === 1, heights.join(" | "))
    await shot(page, "tree-light")
    const [saved] = await Promise.all([page.waitForEvent("download"), item(/notes\.txt/).click()])
    pass(
      "a nested file downloads under its own name with its content",
      saved.suggestedFilename() === "notes.txt" && readFileSync(await saved.path(), "utf8") === "hello",
    )
    const [whole] = await Promise.all([
      page.waitForEvent("download"),
      dialog.getByRole("button", { name: "Download folder" }).click(),
    ])
    pass("the whole folder downloads", readFileSync(await whole.path(), "utf8") === content["00000000000000d1"])
    pass("no page error, nothing refused by the page's policy", problems.length === 0, problems.join(" | "))
    await page.context().close()
  }),
  flow("dark and narrow", async () => {
    const { page } = await open("dark", 390)
    await page.getByTitle("Open project").click()
    await page.getByRole("treeitem", { name: /src/ }).click()
    await page.getByRole("treeitem", { name: /main\.go/ }).waitFor()
    const wide = await page.evaluate(() => document.documentElement.scrollWidth - innerWidth)
    pass("the tree fits a phone's width", wide <= 0, `${wide} px over`)
    await shot(page, "tree-dark-390")
    await page.keyboard.press("Escape")
    await page.getByTitle("Open empty").click()
    await page.getByText("This folder is empty").waitFor()
    pass("an empty folder says so", true)
    await page.context().close()
  }),
  flow("several in one link", async () => {
    const { page } = await open("light")
    let shared
    await page.route("**/machines/m1/inbox/share?*", (route) => {
      shared = route.request().postDataJSON()
      return route.fulfill({
        status: 409,
        json: { error: { code: "machine_offline", message: "The machine is offline." } },
      })
    })
    await tick(page, "project")
    await tick(page, "report.pdf")
    await shot(page, "selected")
    await page.getByRole("button", { name: "Share 2", exact: true }).click()
    const dialog = page.getByRole("dialog")
    await dialog.getByText("Share 2 files and folders").waitFor()
    await dialog.getByText("It opens as a page that lists the files").waitFor()
    await shot(page, "share")
    await dialog.getByRole("button", { name: "Create link" }).click()
    await dialog.getByText(/offline/).waitFor()
    pass(
      "one request names both, and a refusal is shown",
      JSON.stringify(shared?.file_ids) === JSON.stringify(["00000000000000d1", "00000000000000f1"]) &&
        Boolean(shared.access_mode && shared.expires_at),
      JSON.stringify(shared),
    )
    await page.context().close()
  }),
  flow("several sent and deleted", async () => {
    const { page } = await open("light")
    await tick(page, "project")
    await tick(page, "report.pdf")
    await page.getByRole("button", { name: "Send 2", exact: true }).click()
    const dialog = page.getByRole("dialog")
    await dialog.getByText("Send 2 files and folders").waitFor()
    await dialog.getByRole("button", { name: "Choose machine" }).click()
    await page.getByRole("option", { name: /macbook/ }).click()
    await page.keyboard.press("Escape") // the picker stays open
    await dialog.getByRole("button", { name: "Send", exact: true }).click()
    await dialog.getByText(/^Sent 2 of 2 to /).waitFor()
    pass("the machine sends both on", true)
    await shot(page, "sent")
    await dialog.getByRole("button", { name: "Done" }).click()
    await page.getByRole("button", { name: "Delete 2", exact: true }).click()
    const sure = page.getByRole("alertdialog")
    await sure.getByText("Delete 2 files and folders?").waitFor()
    await sure.getByRole("button", { name: "Delete" }).click()
    await page.getByTitle("Open project").waitFor({ state: "detached" })
    pass("both are deleted", (await page.getByTitle("Download report.pdf").count()) === 0)
    await page.context().close()
  }),
])
await browser.close()
if (failed) process.exit(1)
