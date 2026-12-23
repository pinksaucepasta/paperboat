import { expect, test } from "bun:test"
import { renderToStaticMarkup } from "react-dom/server"
import { AudienceChoice, audienceOf, audiences, isGated, upgradeHref, whoOpens } from "@/components/tunnels/free-browser-gate"
import type { Tunnel } from "@/lib/tunnels"

test("on Free a public link is the owner's in a browser and open to code; on Pro it is anyone's", () => {
  expect(audiences[audienceOf("public", false)].label).toBe("Anyone with the link")
  expect(audiences[audienceOf("public", true)]).toEqual({
    label: "Only me, webhooks open",
    detail: "Anyone can call it from code. In a browser, only you.",
  })
  const choice = renderToStaticMarkup(<AudienceChoice name="t" value="webhooks" gated onChange={() => {}} />)
  expect(choice).toContain("Only me, webhooks open")
  expect(choice).not.toContain("Anyone with the link")
})

test("a link says who opens it: its list counts, and a TCP or UDP one is anyone's or only its owner's", () => {
  const link = (over: object) => whoOpens({ kind: "tunnel", access_mode: "public", ...over } as Tunnel).label
  expect(link({ access_mode: "private" })).toBe("Only me")
  expect(link({ access_mode: "private", allowed_viewers: 2 })).toBe("People I choose")
  expect(link({ effective_access: "signin_required_free" })).toBe("Only me, webhooks open")
  expect(link({ allowed_viewers: 2 })).toBe("People I choose, webhooks open")
  expect(link({ target: { scheme: "udp", address: "localhost:1" } })).toBe("Anyone with the address")
  expect(link({ access_mode: "private", target: { scheme: "tcp", address: "localhost:1" } })).toBe("Only me")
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
