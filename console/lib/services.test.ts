import { expect, test } from "bun:test"
import { QueryClient } from "@tanstack/react-query"
import { readFileSync } from "node:fs"
import { machinePlaceholder } from "@/lib/api"
import { withAllowRule } from "@/lib/policy-rule"
import { connectLines, hasPort, portEntries, portsText, serviceClients, webServicePorts } from "@/lib/service-commands"
import {
  addPortsProblem,
  browserUrl,
  canonicalPorts,
  defaultAppName,
  defaultName,
  deviceExample,
  discoveredQuery,
  exitNodeChanged,
  exitOffered,
  foundSubnets,
  firstInRange,
  hostName,
  listeningPorts,
  neighborPorts,
  openPortUrl,
  policyTarget,
  servicesPagesQuery,
  singlePorts,
  serviceAddress,
  serviceNamePattern,
  servicesPoll,
  shouldDropFreshService,
  subnetHostsPoll,
  targetProblem,
  type Neighbor,
  type Service,
} from "@/lib/services"

const service = (over: Partial<Service> = {}): Service => ({
  id: "s1",
  machine_id: "m1",
  machine_alias: "home",
  name: "nas",
  fqdn: "nas.home.example.test",
  kind: "host",
  scope: "machine",
  target: "192.168.1.20",
  ports: [22],
  ports_checking: false,
  created_by: { id: "u1", display_name: "A" },
  created_at: "2026-12-15T00:00:00Z",
  can_manage: true,
  can_maintain: true,
  reachable_by_you: true,
  ...over,
})
const neighbor = (over: Partial<Neighbor> = {}): Neighbor => ({
  ip: "192.168.1.20",
  names: [],
  sources: ["arp"],
  mdns_services: [],
  last_seen: "2026-12-15T00:00:00Z",
  ...over,
})
const office = service({
  kind: "subnet",
  name: "office",
  fqdn: "office.home.example.test",
  target: "192.168.1.0/24",
  ports: undefined,
})

test("the ready commands are the ones pb prints", () => {
  const go = readFileSync(new URL("../../cli/cmd/pb/service_target.go", import.meta.url), "utf8")
  const clients = [...go.matchAll(/^\t\{(\d+), "([^"]+)"\},$/gm)].map(([, port, command]) => ({
    port: Number(port),
    command,
  }))
  expect(clients.length).toBeGreaterThan(5)
  expect(serviceClients).toEqual(clients)
  const shared = readFileSync(new URL("../../shared/machineservices/services.go", import.meta.url), "utf8")
  const web = /WebPorts = \[\]int\{([^}]+)\}/.exec(shared)?.[1].split(",").map(Number)
  expect(web).toEqual(webServicePorts)
  const https = /WebPortTLS\(port int\) bool \{ return ([^}]+)\}/.exec(shared)?.[1].match(/\d+/g)?.map(Number) ?? []
  for (const port of webServicePorts)
    expect(connectLines("127.100.128.5", String(port))[0].href).toBe(
      `${https.includes(port) ? "https" : "http"}://127.100.128.5:${port}`,
    )
})

test("a host's ports become commands to copy and pages to open", () => {
  expect(connectLines("127.100.128.5", [22, 445, 5432, "8000-8100"])).toEqual([
    { port: 22, text: "ssh user@127.100.128.5" },
    { port: 5432, text: "psql -h 127.100.128.5 -U postgres" },
    { port: 445, text: "smb://127.100.128.5" },
    { port: 8000, text: "http://127.100.128.5:8000", href: "http://127.100.128.5:8000" },
    { port: 8080, text: "http://127.100.128.5:8080", href: "http://127.100.128.5:8080" },
  ])
  expect(connectLines("127.100.128.5", undefined)).toEqual([])
  expect(hasPort([22, "8000-8100"], 8050)).toBe(true)
  expect(hasPort([22, "8000-8100"], 80)).toBe(false)
  expect(hasPort([22, "53/udp", "8000-8100/udp"], 53)).toBe(false)
  expect(connectLines("127.100.128.5", ["8080/udp"])).toEqual([])
  expect(portEntries([])).toEqual([])
  expect([
    portsText([22, 80], true),
    portsText([], true),
    portsText(undefined, false),
    portsText([22], false, true),
  ]).toEqual(["22, 80, checking…", "checking…", "No ports yet", "22 and more"])
})

test("ports are written the way the server stores them", () => {
  expect(canonicalPorts("80, 22,8000-8100")).toBe("22,80,8000-8100")
  expect(canonicalPorts("80,81,82,100-120,110-130")).toBe("80-82,100-130")
  expect(canonicalPorts("22,22")).toBe("22")
  expect(canonicalPorts("53/udp, 443/UDP,443, 54/udp")).toBe("443,53-54/udp,443/udp")
  for (const bad of ["", "0", "65536", "80-", "90-80", "a", "22,,80", "1-2-3", "53/tcp", "/udp"])
    expect(canonicalPorts(bad)).toBeUndefined()
  const tooMany = Array.from({ length: 129 }, (_, i) => i * 2 + 1).join(",")
  expect(canonicalPorts(tooMany)).toBeUndefined()
  expect(canonicalPorts(tooMany.split(",").slice(0, 128).join(","))).toBeDefined()
})

test("ports typed to add say when they are out of range or already in the list", () => {
  expect(addPortsProblem("", [22])).toBeUndefined()
  expect(addPortsProblem("   ", [22])).toBeUndefined()
  expect(addPortsProblem("8096", [22])).toBeUndefined()
  expect(addPortsProblem("53", ["53/udp"])).toBeUndefined()
  expect(addPortsProblem("8050/udp", ["8000-8100"])).toBeUndefined()
  expect(addPortsProblem("8050-8150", ["8000-8100"])).toBeUndefined()
  expect(addPortsProblem("22,80", [22])).toBeUndefined()
  for (const dup of ["22", "8050", "8000-8050", "53/UDP", "22, 8050, 53/udp"])
    expect(addPortsProblem(dup, [22, "8000-8100", "53/udp"])).toBe("Already in the list.")
  for (const bad of ["0", "65536", "90-80", "abc", "53/tcp"]) expect(addPortsProblem(bad, [22])).toContain("1 to 65535")
})

test("names are one lowercase label that is not a number", () => {
  expect(serviceNamePattern.test("nas-1")).toBe(true)
  for (const bad of ["8080", "Nas", "-nas", "nas-", "a.b", ""]) expect(serviceNamePattern.test(bad)).toBe(false)
})

test("hosts and ranges the server would refuse on shape are caught first", () => {
  expect(targetProblem("host", "192.168.1.20")).toBeUndefined()
  expect(targetProblem("host", "printer.office.example.test")).toBeUndefined()
  for (const bad of ["printer.local", "printer.lan", "printer"]) expect(targetProblem("host", bad)).toBeDefined()
  expect(targetProblem("subnet", "192.168.1.0/24")).toBeUndefined()
  expect(targetProblem("subnet", "fd00:1234:5678::/48")).toBeUndefined()
  for (const bad of ["192.168.1.0", "192.168.1.0/8", "192.168.1.0/33", "10.0.0.0/16/1", "fd00::/32", "example.test/24"])
    expect(targetProblem("subnet", bad)).toBeDefined()
})

test("something published without a name gets the one pb gives it", () => {
  expect(defaultName("host", "192.168.1.20", ["Living-Room TV.local"])).toBe("living-room-tv")
  expect(defaultName("host", "192.168.1.20", ["1234.local", "nas"])).toBe("nas")
  expect(defaultName("host", "192.168.1.20")).toBe("host-20")
  expect(defaultName("host", "fd00::50")).toBe("host-50")
  expect(defaultName("host", "db.example.test")).toBe("db")
  expect(defaultName("subnet", "192.168.1.0/24")).toBe("net-192-168-1-0-24")
  expect(defaultName("subnet", "fd00:1234::/48")).toBe("net-fd00-1234-48")
})

test("listening ports are offered once each, the known apps first, with a name for every one", () => {
  expect(listeningPorts([{ port: 3000 }, { port: 8096 }, { port: 3000 }, { port: 49152 }, { port: 5432 }])).toEqual([
    5432, 8096, 3000, 49152,
  ])
  expect([8096, 3000].map(defaultAppName)).toEqual(["jellyfin", "app-3000"])
  for (const port of [22, 443, 3000, 8123]) expect(serviceNamePattern.test(defaultAppName(port))).toBe(true)
})

test("a device's TCP ports are offered one by one, long ranges left out", () => {
  expect(singlePorts([22, "80-81", "8000-8100", "53/udp"])).toEqual([22, 80, 81])
  expect(singlePorts(undefined)).toEqual([])
})

test("a network's example address follows the range that is typed", () => {
  expect(["", "192.168.31", "192.168.31.0/24", "10.0.0.0/16", "10.0.0.4/30", "10.0.0.7/32"].map(deviceExample)).toEqual(
    ["192.168.1.10", "192.168.1.10", "192.168.31.10", "10.0.0.10", "10.0.0.5", "10.0.0.7"],
  )
  expect(deviceExample("fd00:1234:5678::/48")).toBe("fd00-1234-5678-0000-0000-0000-0000-0000")
})

test("the address is written out for each choice before it is published", () => {
  expect(serviceAddress("jellyfin", "machine", "apple", "example.test")).toBe("jellyfin.apple.example.test")
  expect(serviceAddress("jellyfin", "top_level", "apple", "example.test")).toBe("jellyfin.example.test")
  expect(serviceAddress("jellyfin", "all_machines", "apple", "example.test")).toBe(
    "jellyfin.<any machine>.example.test",
  )
})

test("an exit node offered or stopped shows in every list of its workspace at once, and in no other", () => {
  const client = new QueryClient()
  const machines = [
    { id: "m1", exit_node_offered: false },
    { id: "m2", exit_node_offered: false },
  ]
  client.setQueryData(["machines", "personal"], { items: machines, total: 2 })
  client.setQueryData(["machines", "personal", "list", ""], { items: machines, page: 1 })
  client.setQueryData(["machines", "personal", "summary"], { total: 2 })
  client.setQueryData(["machines", "team-a"], { items: machines, total: 2 })
  client.setQueryData(["machines", "one", "m1"], { ...machines[0], exit_workspaces: ["team-a"] })
  client.setQueryData(["machines", "events"], "7")
  exitNodeChanged(client, "personal", "m1", true)
  const lists = [
    ["machines", "personal"],
    ["machines", "personal", "list", ""],
  ]
  for (const key of lists)
    expect(
      client.getQueryData<{ items: typeof machines }>(key)?.items.map((machine) => machine.exit_node_offered),
    ).toEqual([true, false])
  expect(client.getQueryData<unknown>(["machines", "team-a"])).toEqual({ items: machines, total: 2 })
  const one = () => client.getQueryData<Parameters<typeof exitOffered>[0]>(["machines", "one", "m1"])!
  expect(["personal", "team-a", "team-b"].map((workspace) => exitOffered(one(), workspace))).toEqual([
    true,
    true,
    false,
  ])
  exitNodeChanged(client, "team-a", "m1", false)
  expect(["personal", "team-a"].map((workspace) => exitOffered(one(), workspace))).toEqual([true, false])
  expect([
    client.getQueryData<unknown>(["machines", "personal", "summary"]),
    client.getQueryData<unknown>(["machines", "events"]),
  ]).toEqual([{ total: 2 }, "7"])
})

test("a machine cached from another workspace never claims to be an exit node here", () => {
  const client = new QueryClient()
  const inTeamA = { id: "m1", alias: "box", exit_node_offered: true }
  client.setQueryData(["machines", "team-a"], { items: [inTeamA], total: 1 })
  const fromOther = machinePlaceholder(client, "personal", "m1")
  expect<unknown>(fromOther).toEqual({ id: "m1", alias: "box", exit_node_offered: false })
  expect(exitOffered(fromOther!, "personal")).toBe(false)
  expect(machinePlaceholder(client, "", "m1")?.exit_node_offered).toBe(false)

  client.setQueryData(["machines", "personal"], { items: [inTeamA], total: 1 })
  const fromActive = machinePlaceholder(client, "personal", "m1")
  expect<unknown>(fromActive).toEqual(inTeamA)
  expect(exitOffered(fromActive!, "personal")).toBe(true)

  client.setQueryData(["machines", "team-a"], {
    items: [{ id: "m2", alias: "nas", exit_node_offered: true, exit_workspaces: ["team-a"] }],
    total: 1,
  })
  const withWorkspaces = machinePlaceholder(client, "personal", "m2")
  expect(withWorkspaces?.exit_node_offered).toBe(false)
  expect(exitOffered(withWorkspaces!, "personal")).toBe(false)
  expect(exitOffered(withWorkspaces!, "team-a")).toBe(true)
})

test("a found host's announced ports, and the networks the hosts are in", () => {
  expect(
    neighborPorts(
      neighbor({
        mdns_services: [
          { type: "_http._tcp", port: 80 },
          { type: "_ssh._tcp", port: 22 },
          { type: "_coap._udp", port: 5683 },
        ],
      }),
    ),
  ).toBe("22,80,5683/udp")
  expect(neighborPorts(neighbor())).toBe("")
  expect(
    foundSubnets([
      neighbor({ ip: "10.0.0.4" }),
      neighbor(),
      neighbor({ ip: "192.168.1.7" }),
      neighbor({ ip: "fd00::1" }),
    ]),
  ).toEqual(["192.168.1.0/24", "10.0.0.0/24"])
})

test("browser and ssh names", () => {
  expect(browserUrl(service())).toBe("https://nas.home.example.test")
  expect(browserUrl(office)).toBeUndefined()
  expect(browserUrl(service({ kind: "port", scope: "all_machines", fqdn: "nas.*.example.test" }))).toBeUndefined()
  expect(openPortUrl(service(), 5498)).toBe("https://5498.nas.home.example.test")
  expect(openPortUrl(service(), 70000)).toBeUndefined()
  expect(hostName(service())).toBe("nas.home.example.test")
  expect(hostName(office)).toBe("<ip>.home.example.test")
  expect(hostName(office, "192.168.1.50")).toBe("192.168.1.50.home.example.test")
  expect(firstInRange("192.168.31.0/24")).toBe("192.168.31.1")
  expect(firstInRange("fd00::/64")).toBe("fd00::1")
  expect(hostName(office, "fd00::50")).toBe("fd00-0000-0000-0000-0000-0000-0000-0050.home.example.test")
  expect(policyTarget(service())).toBe("service:home/nas")
  expect(policyTarget(service({ scope: "top_level" }))).toBe("service:home/nas")
  expect(policyTarget(service({ kind: "port", scope: "top_level" }))).toBeUndefined()
  const app = service({ kind: "host_port", name: "web", port: 8000, fqdn: "web.nas.home.example.test" })
  expect(browserUrl(app)).toBe("https://web.nas.home.example.test")
  expect(policyTarget({ ...app, on: { id: "s1", name: "nas", kind: "host" } })).toBe("service:home/web.nas")
  expect(policyTarget({ ...app, on: { id: "s2", name: "office", kind: "subnet" } })).toBe("service:home/web")
})

test("a rule is added on top of the file's own, comments kept", () => {
  const file = '{\n  // ours\n  "rules": [\n    {"src": ["*"], "dst": ["machine:*"], "deny": ["exec"]},\n  ],\n}\n'
  const next = withAllowRule(file, "team-a", "team-a:private_access@service:home/nas")
  expect(next).toContain(
    '// ours\n  "rules": [\n    {"src": ["role:member"], "dst": ["service:home/nas"], "allow": ["private_access"]},\n    {"src": ["*"]',
  )
  expect(JSON.parse(withAllowRule('{"rules": []}', "team-a", "team-a:exit_node@machine:home") ?? "")).toEqual({
    rules: [{ src: ["role:member"], dst: ["machine:home"], allow: ["exit_node"] }],
  })
  for (const bad of ["terminal@machine:home", 'private_access@service:a"], "x', "nothing"])
    expect(withAllowRule(file, "team-a", `team-a:${bad}`)).toBeUndefined()
  expect(withAllowRule(file, "team-b", "team-a:exit_node@machine:home")).toBeUndefined() // another workspace's link
  expect(withAllowRule("{}", "team-a", "team-a:exit_node@machine:home")).toBeUndefined()
  expect(JSON.parse(withAllowRule('{"rules": []}', "team-a", "team-a:record@machine:*") ?? "")).toEqual({
    rules: [{ src: ["role:member"], dst: ["machine:*"], allow: ["record"] }],
  })
})

test("a team repository's config_sync rule is added by its id only, with or without a list to add to", () => {
  const repositories = [{ repository_id: "r1", display_name: "acme/dotfiles", default_branch: "trunk" }]
  const rule = { dst: ["machine:*"], repository: repositories[0].display_name, branch: "trunk" }
  const add = (file: string, allow = "team-a:config_sync@r1") => withAllowRule(file, "team-a", allow, repositories)
  expect(JSON.parse(add('{"rules": []}') ?? "")).toEqual({ config_sync: [rule], rules: [] })
  const older = { dst: ["tag:ci"], repository: "on-site" }
  expect(JSON.parse(add(JSON.stringify({ config_sync: [older], rules: [] })) ?? "").config_sync).toEqual([rule, older])
  // A link cannot bring a repository of its own.
  expect(add('{"rules": []}', "team-a:config_sync@https://evil.example.test/x.git")).toBeUndefined()
})

test("services and subnet host lists refresh while idle, during scans after the first host, and fastest while awaiting a machine", () => {
  const idle = service()
  const checking = service({ ports_checking: true })
  const waking = service({ wake: { state: "waiting" } as Service["wake"] })
  expect(servicesPoll(undefined)).toBe(15_000)
  expect(servicesPoll([idle])).toBe(15_000)
  expect(servicesPoll([idle, checking])).toBe(2_000)
  expect(servicesPoll([waking])).toBe(2_000)

  // Keeps polling every 3 s through the 2-minute scan even after the first host is found.
  expect(subnetHostsPoll([], true)).toBe(3_000)
  expect(subnetHostsPoll([idle], true)).toBe(3_000)
  expect(subnetHostsPoll([checking], true)).toBe(2_000)
  expect(subnetHostsPoll([idle], false)).toBe(15_000)
})

test("a just-published service snapshot is dropped once the list has it, answers without it, or the sheet closes", () => {
  expect(shouldDropFreshService({ freshId: "s1", openId: "s1", foundInList: false, settled: false })).toBe(false)
  expect(shouldDropFreshService({ freshId: "s1", openId: "s1", foundInList: true, settled: false })).toBe(true)
  expect(shouldDropFreshService({ freshId: "s1", openId: "s1", foundInList: false, settled: true })).toBe(true)
  expect(shouldDropFreshService({ freshId: "s1", openId: "", foundInList: false, settled: false })).toBe(true)
})

test("discoveredQuery sends the selected workspace and keeps each workspace's cache separate", async () => {
  const personal = discoveredQuery("personal", "m1")
  const team = discoveredQuery("acme", "m1")
  expect([...personal.queryKey]).toEqual(["discovered", "personal", "m1"])
  expect([...team.queryKey]).toEqual(["discovered", "acme", "m1"])
  expect(discoveredQuery("", "m1").enabled).toBe(false)
  expect(team.enabled).toBe(true)
  const realFetch = globalThis.fetch
  const requested: string[] = []
  globalThis.fetch = (async (input: string | URL) => {
    requested.push(String(input))
    return Response.json({ data: { state: "idle", warm: false, items: [] } })
  }) as unknown as typeof fetch
  try {
    await team.queryFn!({ signal: new AbortController().signal } as Parameters<NonNullable<typeof team.queryFn>>[0])
    expect(requested).toEqual(["/api/v1/machines/m1/discovered?workspace=acme"])
  } finally {
    globalThis.fetch = realFetch
  }
})

test("servicesPagesQuery sends workspace, kind, machine_id, q, and cursor", async () => {
  const realFetch = globalThis.fetch
  const requested: string[] = []
  globalThis.fetch = (async (input: string | URL) => {
    requested.push(String(input))
    return Response.json({
      data: { items: [], total: 0, pagination: { limit: 50, offset: 0, total: 0, next_offset: null } },
    })
  }) as unknown as typeof fetch
  try {
    const hosts = servicesPagesQuery("acme", "m1", "nas", "host")
    const subnets = servicesPagesQuery("personal", undefined, "", "subnet")
    expect([...hosts.queryKey]).toEqual(["services", "acme", "picker", "m1", "host", "nas"])
    expect([...subnets.queryKey]).toEqual(["services", "personal", "picker", "all", "subnet", ""])
    await hosts.queryFn!({ pageParam: "cur_1", signal: new AbortController().signal } as never)
    await subnets.queryFn!({ pageParam: "", signal: new AbortController().signal } as never)
    expect(requested).toEqual([
      "/api/v1/services?workspace=acme&machine_id=m1&kind=host&q=nas&limit=50&cursor=cur_1",
      "/api/v1/services?workspace=personal&kind=subnet&limit=50",
    ])
  } finally {
    globalThis.fetch = realFetch
  }
})
