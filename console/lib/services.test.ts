import { expect, test } from "bun:test"
import {
  canonicalPorts,
  defaultName,
  neighborPorts,
  openPortUrl,
  openUrl,
  portEntries,
  serviceAddress,
  serviceNamePattern,
  servesPort,
  sshCommand,
  targetProblem,
  type Neighbor,
  type Service,
} from "@/lib/services"

const service = (over: Partial<Service>): Service => ({
  id: "s1",
  machine_id: "m1",
  machine_alias: "home",
  name: "nas",
  fqdn: "nas.home.example.test",
  kind: "host",
  scope: "machine",
  target: "192.168.1.20",
  ports: "22",
  created_by: { id: "u1", display_name: "A" },
  created_at: "2026-12-15T00:00:00Z",
  shadowed: false,
  can_manage: true,
  reachable_by_you: true,
  ...over,
})
const neighbor = (over: Partial<Neighbor>): Neighbor => ({
  ip: "192.168.1.20",
  names: [],
  sources: ["arp"],
  mdns_services: [],
  last_seen: "2026-12-15T00:00:00Z",
  ...over,
})

test("ports are written the way the server stores them", () => {
  expect(canonicalPorts("80, 22,8000-8100")).toBe("22,80,8000-8100")
  expect(canonicalPorts("80,81,82,100-120,110-130")).toBe("80-82,100-130")
  expect(canonicalPorts("22,22")).toBe("22")
})

test("a list that is not ports is refused", () => {
  for (const bad of ["", "0", "65536", "80-", "90-80", "a", "22,,80", "1-2-3"]) expect(canonicalPorts(bad)).toBeUndefined()
  const tooMany = Array.from({ length: 33 }, (_, i) => i * 2 + 1).join(",")
  expect(canonicalPorts(tooMany)).toBeUndefined()
  expect(canonicalPorts(tooMany.split(",").slice(0, 32).join(","))).toBeDefined()
})

test("names are one lowercase label that is not a number", () => {
  expect(serviceNamePattern.test("nas-1")).toBe(true)
  for (const bad of ["8080", "Nas", "-nas", "nas-", "a.b", ""]) expect(serviceNamePattern.test(bad)).toBe(false)
})

test("the address preview follows the scope", () => {
  expect(serviceAddress("machine", "nas", "home", "example.test")).toBe("nas.home.example.test")
  expect(serviceAddress("top_level", "nas", "home", "example.test")).toBe("nas.example.test")
  expect(serviceAddress("all_machines", "nas", undefined, "example.test")).toBe("nas.<machine>.example.test")
})

test("hosts and ranges the server would refuse on shape are caught first", () => {
  expect(targetProblem("host", "192.168.1.20")).toBeUndefined()
  expect(targetProblem("host", "printer.office.example.test")).toBeUndefined()
  expect(targetProblem("host", "printer.local")).toBeDefined()
  expect(targetProblem("host", "printer.lan")).toBeDefined()
  expect(targetProblem("host", "printer")).toBeDefined()
  expect(targetProblem("subnet", "192.168.1.0/24")).toBeUndefined()
  expect(targetProblem("subnet", "fd00:1234:5678::/48")).toBeUndefined()
  for (const bad of ["192.168.1.0", "192.168.1.0/8", "192.168.1.0/33", "10.0.0.0/16/1", "fd00::/32", "example.test/24"])
    expect(targetProblem("subnet", bad)).toBeDefined()
})

test("a discovered host is published under its own name, else its address", () => {
  expect(defaultName(neighbor({ names: ["Living-Room TV.local"] }))).toBe("living-room-tv")
  expect(defaultName(neighbor({ names: [] }))).toBe("host-20")
  expect(defaultName(neighbor({ names: ["1234.local"] }))).toBe("host-20")
  expect(neighborPorts(neighbor({ mdns_services: [{ type: "_ssh._tcp", port: 22 }, { type: "_http._tcp", port: 80 }] }))).toEqual([22, 80])
  expect(neighborPorts(neighbor({}))).toEqual([])
})

test("a service answers on a port only if it lists it, and none lists nothing", () => {
  expect(servesPort(service({ ports: "22,8000-8100" }), 8050)).toBe(true)
  expect(servesPort(service({ ports: "22,8000-8100" }), 80)).toBe(false)
  expect(servesPort(service({ ports: undefined }), 22)).toBe(false)
  expect(portEntries(undefined)).toEqual([])
  expect(portEntries("22,80,8000-8100")).toEqual(["22", "80", "8000-8100"])
  expect(openUrl(service({ ports: undefined }))).toBeUndefined()
  expect(sshCommand(service({ ports: "" }))).toBeUndefined()
})

test("any port opens in a browser through the host's name", () => {
  expect(openPortUrl(service({ ports: "22" }), 5498)).toBe("http://5498.nas.home.example.test")
  expect(openPortUrl(service({ ports: undefined }), 443)).toBe("https://443.nas.home.example.test")
  expect(openPortUrl(service({}), 0)).toBeUndefined()
  expect(openPortUrl(service({}), 70000)).toBeUndefined()
  expect(openPortUrl(service({ kind: "subnet", target: "192.168.1.0/24" }), 80)).toBeUndefined()
  expect(openPortUrl(service({ kind: "port", port: 8096, ports: undefined, target: undefined }), 80)).toBeUndefined()
})

test("ssh and browser actions appear only where they can work", () => {
  expect(sshCommand(service({ ports: "22,80" }))).toBe("ssh nas.home.example.test")
  expect(sshCommand(service({ ports: "8000-8100" }))).toBeUndefined()
  expect(sshCommand(service({ kind: "subnet", target: "192.168.1.0/24", ports: "443" }))).toBeUndefined()
  expect(sshCommand(service({ kind: "port", port: 22, ports: undefined, target: undefined }))).toBe("ssh nas.home.example.test")
  expect(openUrl(service({ ports: "22" }))).toBeUndefined()
  expect(openUrl(service({ ports: "80,443" }))).toBe("https://nas.home.example.test")
  expect(openUrl(service({ ports: "80" }))).toBe("http://nas.home.example.test")
  expect(openUrl(service({ kind: "port", port: 8096, ports: undefined, target: undefined }))).toBe("http://nas.home.example.test")
  expect(openUrl(service({ kind: "subnet", target: "192.168.1.0/24" }))).toBeUndefined()
})
