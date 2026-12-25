// Browser check of folders on the Files page against the stub (scripts/pages-stub.mjs): folders opening in the list, files
// inside them, and Share, Send and Delete for several selected rows. The pictures are taken first. Nothing real is read or changed.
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
const file = (id, name, size) => ({ id: `00000000000000${id}`, name, size, received_at })
const folder = (id, name, children, more) => ({
  ...file(id, name, 0),
  folder: true,
  items: children.length,
  children,
  ...more,
})
// No "/": no file's name has one. And no "src", which the folder beside it is found by.
const markup = "<img alt=x onerror=alert(1)>.md"
const inbox = [
  file("e1", ".env", 6),
  folder("d1", "project", [
    folder("d2", "src", [
      folder("d3", "deep", [file("f4", "notes.txt", 5)]),
      file("e2", ".env", 9),
      file("f3", "main.go", 2_100),
    ]),
    file("f2", markup, 12),
  ]),
  folder("d5", "empty", []),
  folder("d6", "photos", [file("f5", "beach.jpg", 3_400_000), file("f6", "mountain.jpg", 2_800_000)], {
    left_out: true,
  }),
  file("f1", "report.pdf", 4_200_000),
  file("f7", "release-notes.md", 8_300),
]
const content = {
  "00000000000000e1": "TOP=1\n",
  "00000000000000e2": "NESTED=1\n",
  "00000000000000f4": "hello",
  "00000000000000d1": "a zip of the folder",
}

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
  await page.getByTitle("Open project", { exact: true }).waitFor()
  return { page, problems }
}
const shot = async (page, name) => {
  if (!shots) return
  // A chevron or a box may still be turning; a skeleton's pulse never ends, so only transitions are waited for.
  await page.evaluate(() =>
    Promise.all(
      document
        .getAnimations()
        .filter((one) => one instanceof CSSTransition)
        .map((one) => one.finished.catch(() => undefined)),
    ),
  )
  await page.screenshot({ caret: "initial", path: `${shots}/inbox-${name}.png` })
}
const flow = async (name, run) => run().catch((error) => pass(name, false, error.message.split("\n")[0]))

/** Two levels of one folder open, and a second folder beside it. */
const openFolders = async (page) => {
  await page.getByTitle("Open project", { exact: true }).click()
  await page.getByTitle("Open src", { exact: true }).click()
  await page.getByTitle("Download main.go", { exact: true }).waitFor()
  await page.getByTitle("Open photos", { exact: true }).click()
  await page.getByTitle("Download beach.jpg", { exact: true }).waitFor()
}

const button = (page, name) => page.getByRole("button", { name, exact: true })
const box = (page, name) => page.getByRole("checkbox", { name: `Select ${name}`, exact: true })
const rows = (page) => page.locator("tbody tr:has([role=checkbox])")
/** The row of an entry by its path, which its box is named by: two folders may hold the same name. */
const rowOf = (page, path) => page.locator("tbody tr", { has: box(page, path) })
const heights = (locator) => locator.evaluateAll((all) => all.map((one) => one.getBoundingClientRect().height))
const even = (values) => values.length > 1 && Math.max(...values) - Math.min(...values) <= 1
const left = (locator) => locator.evaluate((one) => one.getBoundingClientRect().left)
/** Where the text of every filled Size cell ends, the header's first. */
const sizeEdges = (page) =>
  page.locator("table tr > :nth-child(3)").evaluateAll((cells) =>
    cells
      .filter((cell) => cell.textContent.trim())
      .map((cell) => {
        const range = document.createRange()
        range.selectNodeContents(cell)
        return range.getBoundingClientRect().right
      }),
  )
const saved = async (page, start) => {
  const [download] = await Promise.all([page.waitForEvent("download"), start()])
  return { name: download.suggestedFilename(), text: readFileSync(await download.path(), "utf8") }
}
const menu = async (page, row, entry) => {
  await button(page, `Actions for ${row}`).click()
  await page.getByRole("menuitem", { name: entry, exact: true }).click()
  await page.getByRole("menu").waitFor({ state: "detached" })
}

await flow("pictures", async () => {
  for (const [name, scheme, width] of [
    ["list-open-light", "light", 1280],
    ["list-open-dark", "dark", 1280],
    ["list-open-390", "light", 390],
    ["list-open-dark-390", "dark", 390],
  ]) {
    const { page, problems } = await open(scheme, width)
    await openFolders(page)
    await shot(page, name)
    const tall = await heights(rows(page))
    pass(`${name}: every row is as high as the others`, even(tall), tall.join(" | "))
    const note = await page.getByText("Links aren’t listed.", { exact: true }).boundingBox()
    pass(`${name}: the note is one line`, note.height < 24, `${note.height} px`)
    const wide = await page.evaluate(() => document.documentElement.scrollWidth - innerWidth)
    pass(`${name} fits its width`, wide <= 0, `${wide} px over`)
    pass(`${name}: no page error`, problems.length === 0, problems.join(" | "))
    await page.context().close()
  }
  const { page } = await open("light", 1280)
  await openFolders(page)
  await box(page, "photos/beach.jpg").click()
  await box(page, "project").click()
  await box(page, "project/src/main.go").click()
  await page.getByRole("button", { name: /^Delete \d+$/ }).waitFor()
  await shot(page, "list-selected-light")
  await page.context().close()
})

await Promise.all([
  flow("folders open in the list", async () => {
    const { page, problems } = await open("light", 1280)
    pass("nothing nested is there before its folder opens", (await button(page, "src").count()) === 0)
    await button(page, "project").click()
    await button(page, "src").click()
    await button(page, "main.go").waitFor()
    pass(
      "two levels open in the list, under their folders",
      (await button(page, "src").getAttribute("aria-expanded")) === "true" &&
        (await page.getByRole("dialog").count()) === 0,
    )
    pass(
      "a name with HTML in it is text",
      (await button(page, markup).count()) === 1 && (await page.locator("img[alt=x]").count()) === 0,
    )
    await button(page, "photos").click()
    await button(page, "beach.jpg").waitFor()
    pass("a second folder is open at once", (await button(page, "main.go").count()) === 1)
    pass(
      "only the folder that leaves something out says so",
      (await page.getByText("Links aren’t listed.", { exact: true }).count()) === 1,
    )
    await button(page, "empty").click()
    const none = page.locator("tbody tr", { hasText: "Empty folder" })
    await none.waitFor()
    const tall = [...(await heights(rows(page))), ...(await heights(none))]
    pass("an empty folder has one row, as high as the others", even(tall), tall.join(" | "))
    const edges = await sizeEdges(page)
    pass("every size ends where the column's header does", even(edges), edges.join(" | "))
    const icon = (name) => button(page, name).locator("xpath=preceding-sibling::*[1]")
    const steps = [
      (await left(icon("src"))) - (await left(button(page, "project"))),
      (await left(icon("main.go"))) - (await left(button(page, "src"))),
    ]
    pass(
      "each level's icons stand under the name above",
      steps.every((off) => Math.abs(off) <= 1),
      steps.join(" | "),
    )

    await button(page, "deep").click()
    const note = await saved(page, () => button(page, "notes.txt").click())
    pass("a nested file downloads under its own name", note.name === "notes.txt" && note.text === "hello")
    const whole = await saved(page, () => menu(page, "project", "Download folder"))
    pass("a folder downloads as a zip", whole.name === "project.zip" && whole.text === content["00000000000000d1"])

    await button(page, "Actions for project/src/main.go").click()
    await page.getByRole("menuitem", { name: "Delete", exact: true }).waitFor()
    const entries = (await page.getByRole("menuitem").allInnerTexts()).map((text) => text.trim())
    pass(
      "a nested file's menu is a file's",
      entries.join("|") === "Download|Share link…|Send to…|Delete",
      entries.join("|"),
    )
    await page.getByRole("menuitem", { name: "Delete", exact: true }).click()
    await page.getByRole("alertdialog").getByRole("button", { name: "Delete" }).click()
    await button(page, "main.go").waitFor({ state: "detached" })
    // The Size cell: a phone's second line says the same, hidden here.
    const source = page.locator("tbody tr", { has: button(page, "src") })
    await source.locator("td:nth-child(3)", { hasText: "2 items" }).waitFor()
    const expanded = await Promise.all(
      ["project", "src", "deep", "photos", "empty"].map((name) => button(page, name).getAttribute("aria-expanded")),
    )
    pass(
      "a nested file is deleted, and the folders stay open when the list refreshes",
      expanded.every((one) => one === "true") && (await button(page, "notes.txt").count()) === 1,
      expanded.join(" | "),
    )

    await button(page, "project").click()
    await button(page, "src").waitFor({ state: "detached" })
    pass(
      "closing a folder takes its rows away",
      (await button(page, "notes.txt").count()) === 0 && (await button(page, "beach.jpg").count()) === 1,
    )
    pass("no page error, nothing refused by the page's policy", problems.length === 0, problems.join(" | "))
    await page.context().close()
  }),
  flow("folders by keyboard", async () => {
    const { page } = await open("light")
    const empty = button(page, "empty")
    const shown = page.getByText("Empty folder")
    await empty.focus()
    for (const [key, opens] of [
      ["Enter", true],
      ["Enter", false],
      ["Space", true],
      ["ArrowLeft", false],
      ["ArrowRight", true],
    ]) {
      await page.keyboard.press(key)
      await shown.waitFor({ state: opens ? "visible" : "detached" })
      pass(
        `${key} ${opens ? "opens" : "closes"} a folder`,
        (await empty.getAttribute("aria-expanded")) === String(opens),
      )
    }
    await page.context().close()
  }),
  flow("a folder ticked, then partly", async () => {
    const { page } = await open("light")
    await button(page, "project").click()
    await button(page, "src").click()
    await button(page, "main.go").waitFor()
    const state = (...names) => Promise.all(names.map((name) => box(page, name).getAttribute("aria-checked")))
    await box(page, "project").click()
    const all = await state("project", "project/src", "project/src/main.go", `project/${markup}`)
    pass(
      "a ticked folder shows all it holds as ticked, and counts once",
      all.every((one) => one === "true") && (await button(page, "Delete 1").count()) === 1,
      all.join(" | "),
    )
    await box(page, "project/src/main.go").click()
    const part = await state("project", "project/src", "project/src/main.go", "project/src/deep", `project/${markup}`)
    pass(
      "unticking one of them leaves its folders partly ticked and the rest selected",
      part.join() === "mixed,mixed,false,true,true" && (await button(page, "Delete 3").count()) === 1,
      part.join(" | "),
    )
    pass("a partly ticked box shows a dash, not a check", await box(page, "project").locator("svg").isHidden())
    await button(page, "project").click()
    await button(page, "src").waitFor({ state: "detached" })
    pass("closing the folder keeps the selection", (await button(page, "Delete 3").count()) === 1)
    await box(page, "project").click()
    await button(page, "Delete 1").waitFor()
    pass("a partly ticked folder ticks whole", (await box(page, "project").getAttribute("aria-checked")) === "true")
    await page.context().close()
  }),
  flow("files of two folders", async () => {
    const { page } = await open("light")
    let shared
    await page.route("**/machines/m1/inbox/share?*", (route) => {
      shared = route.request().postDataJSON()
      return route.fulfill({
        status: 409,
        json: { error: { code: "machine_offline", message: "The machine is offline." } },
      })
    })
    await openFolders(page)
    await box(page, "photos/beach.jpg").click()
    await box(page, "project/src/main.go").click()
    await button(page, "Share 2").click()
    const dialog = page.getByRole("dialog")
    await dialog.getByRole("button", { name: "Create link" }).click()
    await dialog.getByText(/offline/).waitFor()
    pass(
      "one link names exactly the two nested files",
      JSON.stringify([...(shared?.file_ids ?? [])].sort()) === JSON.stringify(["00000000000000f3", "00000000000000f5"]),
      JSON.stringify(shared?.file_ids),
    )
    await page.keyboard.press("Escape")
    await dialog.waitFor({ state: "detached" })
    await menu(page, "project/src/main.go", "Delete")
    await page.getByRole("alertdialog").getByRole("button", { name: "Delete" }).click()
    await button(page, "Delete 1").waitFor()
    pass("a deleted file leaves the selection", (await button(page, "Delete 2").count()) === 0)
    await page.context().close()
  }),
  flow("hidden files are files like any other", async () => {
    const { page } = await open("light")
    let shared
    await page.route("**/machines/m1/inbox/share?*", (route) => {
      shared = route.request().postDataJSON()
      return route.fulfill({
        status: 409,
        json: { error: { code: "machine_offline", message: "The machine is offline." } },
      })
    })
    await button(page, "project").click()
    await button(page, "src").click()
    for (const [path, id] of [
      [".env", "00000000000000e1"],
      ["project/src/.env", "00000000000000e2"],
    ]) {
      const got = await saved(page, () => rowOf(page, path).getByRole("button", { name: ".env", exact: true }).click())
      // The browser, not the console, takes the leading dot off a downloaded name.
      pass(`${path} is listed and downloads`, got.name.includes("env") && got.text === content[id], got.name)
      await box(page, path).click()
    }
    await button(page, "Share 2").click()
    const dialog = page.getByRole("dialog")
    await dialog.getByRole("button", { name: "Create link" }).click()
    await dialog.getByText(/offline/).waitFor()
    pass(
      "hidden files are shared like others",
      JSON.stringify([...(shared?.file_ids ?? [])].sort()) === JSON.stringify(["00000000000000e1", "00000000000000e2"]),
      JSON.stringify(shared?.file_ids),
    )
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
    await box(page, "project").click()
    await box(page, "report.pdf").click()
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
    await box(page, "project").click()
    await box(page, "report.pdf").click()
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
    await page.getByTitle("Open project", { exact: true }).waitFor({ state: "detached" })
    pass("both are deleted", (await page.getByTitle("Download report.pdf", { exact: true }).count()) === 0)
    await page.context().close()
  }),
])
await browser.close()
if (failed) process.exit(1)
