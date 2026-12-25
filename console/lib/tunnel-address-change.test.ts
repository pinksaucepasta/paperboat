import { describe, expect, test } from "bun:test"
import { addressChangeReason, addressParts, canMakePermanent, tunnelQuery, type TemporaryTunnel } from "@/lib/tunnels"

describe("address change", () => {
  test("the base domain comes from the tunnel's own address, never from a constant", () => {
    expect(addressParts("https://calm-summer-3476.example.test/")).toEqual({
      label: "calm-summer-3476",
      base: ".example.test",
    })
    expect(addressParts("calm.tunnels.other.example")).toEqual({ label: "calm", base: ".tunnels.other.example" })
    expect(addressParts("nodots")).toEqual({ label: "", base: "nodots" })
  })

  test("every failure code the server sets has its own words", () => {
    const words = [
      "tunnel_address_not_ready",
      "subdomain_taken",
      "address_blocked",
      "tunnel_paused",
      "tunnel_deleted",
    ].map(addressChangeReason)
    expect(new Set(words).size).toBe(5)
    expect(addressChangeReason(undefined)).toBe(addressChangeReason("tunnel_address_not_ready"))
  })

  test("the tunnel is polled faster only while it moves", () => {
    const interval = tunnelQuery("tun_1").refetchInterval as (query: { state: { data: unknown } }) => number
    const at = (state?: string) => interval({ state: { data: state ? { address_change: { state } } : {} } })
    expect(at("moving")).toBeLessThan(at())
    expect(at("failed")).toBe(at())
  })
})

test("a temporary tunnel to a service can be made permanent, a shared file cannot", () => {
  const at = (scheme: string) => canMakePermanent({ target: { scheme, address: "x" } } as TemporaryTunnel)
  expect([at("http"), at("tcp"), at("file")]).toEqual([true, true, false])
})
