import { expect, test } from "bun:test"

import { machineAddressRows, phoneAddress, serviceAddressRows } from "./machine-addresses"

test("a phone IP keeps the last two numbers and the port, and is never made up", () => {
  expect(phoneAddress("127.100.3.7")).toBe("100.127.3.7")
  expect(phoneAddress("127.100.1.1:25565")).toBe("100.127.1.1:25565")
  expect(phoneAddress("127.100.128.1")).toBe("100.127.128.1") // a published service
  for (const other of [undefined, "", "127.0.0.1", "192.168.1.5", "127.100.0.5", "127.100.256.1", "127.100.1.255"])
    expect(phoneAddress(other)).toBeUndefined()
})

const rows = (list: { label: string; address: string }[]) => list.map(({ label, address }) => `${label} ${address}`)

test("a machine lists the addresses it has; a phone, with no IP, none", () => {
  expect(rows(machineAddressRows("homelab", "127.100.1.2", "boats.test"))).toEqual([
    "Address homelab.boats.test",
    "Computer IP 127.100.1.2",
    "App IP 100.127.1.2",
  ])
  expect(machineAddressRows("Google Pixel 6a", undefined, "boats.test")).toEqual([])
})

test("a service lists what its kind has", () => {
  const service = { kind: "host", scope: "machine", fqdn: "nas.homelab.boats.test" } as const
  expect(rows(serviceAddressRows({ ...service, address: "127.100.128.7" }))).toEqual([
    "Address nas.homelab.boats.test",
    "Computer IP 127.100.128.7",
    "App IP 100.127.128.7",
  ])
  // A port is at its machine's IP, whatever address a host would have.
  expect(rows(serviceAddressRows({ ...service, kind: "port", port: 8096 }, "127.100.1.2"))).toEqual([
    "Address nas.homelab.boats.test",
    "Computer IP 127.100.1.2:8096",
    "App IP 100.127.1.2:8096",
  ])
  expect(rows(serviceAddressRows({ ...service, kind: "port", port: 8096 }))).toEqual(["Address nas.homelab.boats.test"])
  expect(serviceAddressRows({ ...service, kind: "subnet" })).toEqual([])
  expect(serviceAddressRows({ ...service, kind: "port", port: 22, scope: "all_machines" }, "127.100.1.2")).toEqual([])
  expect(rows(serviceAddressRows({ ...service, kind: "port", port: 80 }, "127.100.1.2"))).toEqual([
    "Address nas.homelab.boats.test",
    "Computer IP 127.100.1.2:80",
    "App IP 100.127.1.2:80",
  ])
})
