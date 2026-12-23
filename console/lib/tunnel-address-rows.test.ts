import { expect, test } from "bun:test"
import { addressRows, bothLabel } from "@/components/tunnels/tunnel-hostnames"
import type { TunnelDomain, TunnelRoute } from "@/lib/tunnels"

const route = (id: string, protocol: "tcp" | "udp", over: object = {}) =>
  ({
    id,
    protocol,
    priority: 1,
    desired_state: "active",
    host_match: { type: "managed_exact", hostname: "eu.example.test" },
    [`public_${protocol}_port`]: 24567,
    origin: { scheme: protocol, address: "localhost:25565" },
    ...over,
  }) as unknown as TunnelRoute
const domain = (id: string, route_id: string) => ({ id, route_id, hostname: "game.example.test" }) as TunnelDomain

test("TCP and UDP of one service at one port are one row for each address", () => {
  const rows = addressRows([route("t", "tcp"), route("u", "udp")], [domain("dt", "t"), domain("du", "u")])
  expect(rows.map((row) => [row.route.id, row.domain?.id, row.udp?.route.id, row.udp?.domain?.id])).toEqual([
    ["t", undefined, "u", undefined],
    ["t", "dt", "u", "du"],
  ])
  expect(bothLabel(rows[0].route)).toBe("TCP + UDP localhost:25565")
})

test("they stay two rows where the service, the port or the state differs, or only one has the hostname", () => {
  const two = (over: object) => addressRows([route("t", "tcp"), route("u", "udp", over)]).map((row) => row.udp)
  expect(two({ origin: { scheme: "udp", address: "localhost:19132" } })).toEqual([undefined, undefined])
  expect(two({ public_udp_port: 24568 })).toEqual([undefined, undefined])
  expect(two({ desired_state: "disabled" })).toEqual([undefined, undefined])
  expect(addressRows([route("t", "tcp"), route("u", "udp")], [domain("dt", "t")]).map((row) => Boolean(row.udp))).toEqual([true, false])
})
