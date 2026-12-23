import { expect, test } from "bun:test"
import { renderToStaticMarkup } from "react-dom/server"
import { AudienceChoice, audienceOf, audiences, isGated, modeFor, upgradeHref, whoOpens } from "@/components/tunnels/free-browser-gate"
import { TunnelStatus } from "@/components/tunnels/tunnel-status"
import type { Tunnel } from "@/lib/tunnels"

test("on Free a public link is the owner's; on Pro it is anyone's", () => {
  expect(audiences[audienceOf("public", false)].label).toBe("Anyone with the link")
  expect(audienceOf("public", true)).toBe("me")
  const choice = renderToStaticMarkup(<AudienceChoice name="t" value="me" gated onChange={() => {}} />)
  expect(choice).toContain("Only me")
  expect(choice).not.toContain("Anyone with the link")
})

test("only Anyone asks for a public link, on every plan", () => {
  expect(modeFor).toEqual({ me: "private", people: "private", anyone: "public", team: "team" })
})

test("a link says who opens it: its list counts, and a TCP or UDP one is anyone's or only its owner's", () => {
  const link = (over: object) => whoOpens({ kind: "tunnel", access_mode: "public", ...over } as Tunnel).label
  expect(link({ access_mode: "private" })).toBe("Only me")
  expect(link({ access_mode: "private", allowed_viewers: 2 })).toBe("People I choose")
  expect(link({ effective_access: "signin_required_free" })).toBe("Only me")
  expect(link({ allowed_viewers: 2 })).toBe("People I choose")
  expect(link({ target: { scheme: "udp", address: "localhost:1" } })).toBe("Anyone with the address")
  expect(link({ access_mode: "private", target: { scheme: "tcp", address: "localhost:1" } })).toBe("Only me")
})

test("a tunnel's page names the region that is down; the list, with less room, says that it is", () => {
  const tunnel = { kind: "tunnel", desired_state: "active", summary_code: "region_down", region: { id: "r", name: "Europe", online: false } } as Tunnel
  expect(renderToStaticMarkup(<TunnelStatus tunnel={tunnel} named />)).toContain("The region Europe is down")
  expect(renderToStaticMarkup(<TunnelStatus tunnel={tunnel} />)).toContain("Region is down")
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
