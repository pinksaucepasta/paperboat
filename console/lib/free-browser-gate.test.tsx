import { expect, test } from "bun:test"
import { renderToStaticMarkup } from "react-dom/server"
import { AudienceChoice, audiences, isGated, upgradeHref } from "@/components/tunnels/free-browser-gate"

test("on Free a public link says a browser admits only its owner; on Pro it is anyone with the link", () => {
  expect(audiences(false).public.label).toBe("Anyone with the link")
  const free = audiences(true).public
  expect(free.label).toBe("You, plus webhooks and APIs")
  expect(free.detail).toContain("Webhooks and APIs get through")
  const choice = renderToStaticMarkup(<AudienceChoice name="t" value="public" gated onChange={() => {}} />)
  expect(choice).toContain("You, plus webhooks and APIs")
  expect(choice).not.toContain("Anyone with the link")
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
