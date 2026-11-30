import { expect, test } from "bun:test"
import { renderToStaticMarkup } from "react-dom/server"
import { GatedNote, isGated, publicLabel, upgradeHref } from "@/components/tunnels/free-browser-gate"

test("on Free a public link says browsers sign in first and links to Billing; on Pro it is anyone with the address", () => {
  expect(publicLabel(true)).toBe("Anyone, browsers sign in")
  expect(publicLabel(false)).toBe("Anyone with the address")
  const note = renderToStaticMarkup(<GatedNote />)
  // The workspace answer (billing browser_sign_in_required) holds for new links on Paperboat's edges; a link placed on
  // the owner's own edge is exempt, and the note says so rather than claim every link is gated.
  expect(note).toContain(
    "On Free, browser visitors sign in first; APIs and webhooks still pass. Fully public on Pro or on your own edge.",
  )
  expect(note).toContain('href="/billing"')
  expect(note).toContain("Upgrade")
})

test("an existing link shows the server's effective access, not its stored mode", () => {
  expect(isGated({ effective_access: "signin_required_free" })).toBe(true)
  expect(isGated({ effective_access: "public" })).toBe(false)
  expect(isGated({})).toBe(false)
})

test("the upgrade link stays on the console's own Billing page", () => {
  expect(upgradeHref("https://console.example.test/billing?from=tunnel")).toBe("/billing?from=tunnel")
  expect(upgradeHref("javascript:alert(1)")).toBe("/billing")
  expect(upgradeHref(undefined)).toBe("/billing")
  expect(upgradeHref("not a url")).toBe("/billing")
})
