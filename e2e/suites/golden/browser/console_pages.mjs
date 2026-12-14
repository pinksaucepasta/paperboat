// G-30 (console pages): every top-level nav page opens for a signed-in account. For each href in NAV_HREFS the
// driver navigates in the signed-in session, waits for the page to settle, and records what it shows: the final
// path, the navigation status, whether the error boundary text ("Something went wrong", console/app/error.tsx and
// global-error.tsx) is present, whether the page header (PageHeader's breadcrumb-page, console/components/
// page-header.tsx) or an h1 is visible, whether an empty state (data-slot="empty", console/components/ui/empty.tsx)
// is visible, and whether the visit ended at sign-in instead. It returns the observations; g30_activity.py judges
// them, so a crashed page fails the row by name. NAV_HREFS mirrors navigationGroups in console/lib/sections.ts
// (the sidebar hrefs of app-sidebar.tsx); test_g30_console_pages.py fails if the two drift apart.
import { drive, scrub } from "./lib.mjs"
import { atSignIn, settled } from "./pages.mjs"

export const NAV_HREFS = [
  "/", "/terminals", "/previews", "/tunnels", "/files", "/recipes", "/environment", "/config", "/network",
  "/usage", "/logs", "/team", "/access", "/settings/api-tokens", "/billing",
]

const ERROR_BOUNDARY = /Something went wrong/

const visibleText = async (locator) => {
  const found = locator.first()
  if (!(await found.count())) return ""
  return ((await found.innerText({ timeout: 3000 }).catch(() => "")) ?? "").trim()
}

await drive(async (h) => {
  const page = await h.page({ viewport: { width: 1280, height: 1600 } })
  const pages = []
  for (const href of NAV_HREFS) {
    h.step(`open ${href}`)
    let status = 0
    let loadError = ""
    try {
      const response = await page.goto(h.origin + href, { waitUntil: "domcontentloaded" })
      status = response?.status() ?? 0
    } catch (error) {
      loadError = scrub(error?.message ?? error).slice(0, 300)
    }
    try {
      await settled(page, href, 30000, () => atSignIn(h, page).catch(() => false))
    } catch (error) {
      loadError = loadError || scrub(error?.message ?? error).slice(0, 300)
    }
    await page.waitForTimeout(1000) // a crash on load can land just after the shell settles; judge what stays
    const bodyText = await page.locator("body").innerText({ timeout: 3000 }).catch(() => "")
    let path = href
    try {
      path = new URL(page.url()).pathname
    } catch {
      path = page.url().split("?")[0]
    }
    const signedOut = path === "/login" || path.startsWith("/login/") || path === "/auth/sign-in"
      || (await atSignIn(h, page).catch(() => false))
    const breadcrumb = await visibleText(page.locator('header [data-slot="breadcrumb-page"]:visible, header [data-slot="breadcrumb-link"]:visible'))
    const pageHeader = await visibleText(page.locator("header:visible")) // the PageHeader <header> (page-header.tsx)
    const heading = await visibleText(page.locator("h1:visible"))
    const entry = {
      href,
      path,
      status,
      error_boundary: ERROR_BOUNDARY.test(bodyText),
      header: breadcrumb.length > 0 || pageHeader.length > 0 || heading.length > 0,
      empty: (await page.locator('[data-slot="empty"]:visible').count()) > 0,
      signed_out: signedOut,
    }
    if (loadError) entry.error = loadError
    pages.push(entry)
  }
  return { pages }
})
