// Browser check of the page a visitor of a shared folder or of several shared files gets. The machine's own Go code writes
// the pages (TestFolderPageForBrowser in cli/internal/hostruntime/tunnelmanager), so this needs Go and no console.
//   PW_CHROMIUM=<chromium> [PW_MODULE=<playwright-core index.mjs>] [SHOTS=<folder>] node scripts/check-shared-page.mjs
import { execFileSync } from "node:child_process"
import { mkdtempSync, rmSync } from "node:fs"
import { tmpdir } from "node:os"
import { join } from "node:path"
import { fileURLToPath, pathToFileURL } from "node:url"

const { chromium } = await import(process.env.PW_MODULE ?? "playwright-core")
const shots = process.env.SHOTS
let failed = 0
const pass = (step, ok, detail = "") => {
  if (!ok) failed++
  console.log(`${ok ? "PASS" : "FAIL"}  ${step}${detail ? `  (${detail})` : ""}`)
}

const out = mkdtempSync(join(tmpdir(), "shared-page-"))
let browser
try {
  execFileSync("go", ["test", "./internal/hostruntime/tunnelmanager", "-run", "TestFolderPageForBrowser", "-count=1"], {
    cwd: fileURLToPath(new URL("../../cli", import.meta.url)),
    env: { ...process.env, PB_FOLDER_PAGE_OUT: out },
    stdio: "inherit",
  })
  browser = await chromium.launch(process.env.PW_CHROMIUM ? { executablePath: process.env.PW_CHROMIUM } : {})
  const views = [
    ["folder", "light", 1280, "page-light"],
    ["folder", "dark", 1280, "page-dark"],
    ["folder", "light", 390, "page-390"],
    ["folder", "dark", 390, "page-dark-390"],
    ["items", "light", 1280, "items-light"],
    ["items", "dark", 1280],
    ["items", "light", 390],
    ["items", "dark", 390],
  ]
  for (const [file, colorScheme, width, shot] of views) {
    const view = `${file}, ${colorScheme}, ${width} px`
    const context = await browser.newContext({ viewport: { width, height: 900 }, colorScheme })
    const page = await context.newPage()
    await page.goto(pathToFileURL(join(out, `${file}.html`)).href)
    const wide = await page.evaluate(() => document.documentElement.scrollWidth - innerWidth)
    pass(`${view}: no sideways scrolling`, wide <= 0, `${wide} px over`)
    const heights = await page
      .locator("tr")
      .evaluateAll((rows) => rows.map((row) => row.getBoundingClientRect().height))
    // A 44px cell, and up to a pixel of the line between rows; on a phone 56px, with the size under the name.
    const [low, high] = width < 640 ? [56, 56] : [44, 45]
    pass(
      `${view}: every row has the same height`,
      heights.length > 0 && heights.every((height) => height >= low && height <= high),
      heights.join(" | "),
    )
    if (width < 640) {
      const get = await page
        .getByRole("link", { name: /^Download (?!all$)/ })
        .first()
        .boundingBox()
      pass(`${view}: a file's download icon is a full touch target`, get.width >= 44 && get.height >= 44)
    }
    const all = page.getByRole("link", { name: "Download all", exact: true })
    const box = (await all.isVisible()) && (await all.boundingBox())
    pass(`${view}: Download all is visible`, Boolean(box) && box.x >= 0 && box.x + box.width <= width)
    if (shots && shot) await page.screenshot({ path: `${shots}/shared-${shot}.png` })
    await context.close()
  }
} finally {
  await browser?.close()
  rmSync(out, { recursive: true, force: true })
}
if (failed) process.exit(1)
