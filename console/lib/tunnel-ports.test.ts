import { expect, test } from "bun:test"
import { portAddress, portRows, portService } from "@/components/tunnels/tunnel-ports"
import type { TunnelRoute } from "@/lib/tunnels"

const route = (id: string, protocol: string, over: object = {}) =>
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

test("TCP and UDP of one service at one port are one row", () => {
  const rows = portRows([route("w", "http"), route("t", "tcp"), route("u", "udp")])
  expect(rows.map((row) => [row.route.id, row.udp?.id])).toEqual([["t", "u"]])
  expect(portService(rows[0])).toBe("TCP + UDP localhost:25565")
})

test("they stay two rows where the service, the port or the state differs", () => {
  const two = (over: object) => portRows([route("t", "tcp"), route("u", "udp", over)])
  expect(two({ origin: { scheme: "udp", address: "localhost:19132" } }).map(portService)).toEqual([
    "TCP localhost:25565",
    "UDP localhost:19132",
  ])
  expect(two({ public_udp_port: 24568 })).toHaveLength(2)
  expect(two({ desired_state: "disabled" })).toHaveLength(2)
})

test("a port's address is its region's name or an IP address, IPv6 in brackets", () => {
  const at = (hostname?: string) => portAddress(route("t", "tcp", { host_match: { type: "managed_exact", hostname } }))
  expect(at("eu.example.test")).toBe("eu.example.test:24567")
  expect(at("203.0.113.7")).toBe("203.0.113.7:24567")
  expect(at("2001:db8::7")).toBe("[2001:db8::7]:24567")
  expect(at("[2001:db8::7]")).toBe("[2001:db8::7]:24567")
  expect(at()).toBe("")
  expect(portAddress(route("p", "tcp_private", { host_match: { type: "catch_all" } }))).toBe("")
})
