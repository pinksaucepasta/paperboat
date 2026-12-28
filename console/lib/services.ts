"use client"

import { queryOptions, type QueryClient } from "@tanstack/react-query"
import { allPages, api, apiAction, type Data, type Machine, type Schemas } from "@/lib/api"
import { cursorPage } from "@/lib/cursor-pages"
import { queryKeys } from "@/lib/query-keys"

/*
 * Services (GET/POST /v1/services): a name on a machine for one of its own ports, a host on its network, or a whole
 * subnet. Every published host has an address (127.100.128.x) that works in every app on your computers. A name never
 * grants access; reach comes from the access policy.
 */

export type Service = Schemas["Service"]
export type ServiceKind = Service["kind"]
export type ServiceScope = Service["scope"]
export type SubnetHost = Schemas["SubnetHost"]
export type Neighbor = Schemas["LANNeighbor"]
export type ServicePublish = Schemas["ServicePublish"]
export type FrontDesk = Data<"/v1/machines/{machine_id}/front-desk">

const json = { "content-type": "application/json" }
const enc = encodeURIComponent
const at = (workspace: string) => `?${new URLSearchParams({ workspace })}`

/** While a machine checks a host's ports, or whether a woken one came on, its answer is seconds away. */
const awaitingMachine = (items: Pick<Service, "ports_checking" | "wake">[] | undefined) =>
  items?.some((item) => item.ports_checking || item.wake?.state === "waiting") ? 2_000 : false

/** How often a services list refreshes: 2 s while a machine checks ports or wakes a host, else 15 s. */
export const servicesPoll = (items: Pick<Service, "ports_checking" | "wake">[] | undefined) =>
  awaitingMachine(items) || 15_000

/** How often a subnet's hosts refresh: 2 s while checking/waking, 3 s throughout the scan, else 15 s. */
export const subnetHostsPoll = (items: Pick<Service, "ports_checking" | "wake">[] | undefined, scanning: boolean) =>
  awaitingMachine(items) || (scanning ? 3_000 : 15_000)

/** Whether the temporary snapshot of a just-published service can be dropped once the list has it, answered without it, or the sheet closed. */
export const shouldDropFreshService = ({
  freshId,
  openId,
  foundInList,
  settled,
}: {
  freshId: string
  openId: string
  foundInList: boolean
  settled: boolean
}) => freshId !== openId || foundInList || settled

/** One server page of a workspace's services, or of one machine's. */
export const servicesQuery = (workspace: string, machineId: string | undefined, q: string, page: number) =>
  queryOptions({
    queryKey: queryKeys.services(workspace, machineId, q, page),
    queryFn: ({ signal }) =>
      cursorPage<Service>(
        "services",
        { workspace, ...(machineId && { machine_id: machineId }), ...(q && { q }) },
        page,
        signal,
      ),
    // Kept while searching and paging, never from another workspace's or machine's list.
    placeholderData: (previous, query) =>
      query?.queryKey[1] === workspace && query.queryKey[3] === (machineId ?? "all") ? previous : undefined,
    refetchInterval: (query) => servicesPoll(query.state.data?.items),
    enabled: Boolean(workspace),
  })

/** Every service of the list, for its type filter: the server has none. Only asked for when the list has a second page. */
export const allServicesQuery = (workspace: string, machineId: string | undefined, q: string) =>
  queryOptions({
    queryKey: ["services", workspace, "every", machineId ?? "all", q],
    queryFn: ({ signal }) =>
      allPages<Service>(
        "services",
        { workspace, ...(machineId && { machine_id: machineId }), ...(q && { q }) },
        signal,
      ),
    refetchInterval: (query) => servicesPoll(query.state.data?.items),
  })

/** The ports listening on your online machines, as the machines announce them; read again while they are on screen. */
export const listeningQuery = queryOptions({
  queryKey: ["listening"],
  queryFn: async ({ signal }) => (await api<Data<"/v1/machine-services">>("machine-services", { signal })).items,
  staleTime: 0,
  refetchInterval: 10_000,
})

export const publishService = (workspace: string, body: ServicePublish) =>
  api<Service>(`services${at(workspace)}`, { method: "POST", headers: json, body: JSON.stringify(body) })

const patchService = (workspace: string, id: string, body: Schemas["ServiceChange"]) =>
  api<Service>(`services/${enc(id)}${at(workspace)}`, { method: "PATCH", headers: json, body: JSON.stringify(body) })

export const renameService = (workspace: string, id: string, name: string) => patchService(workspace, id, { name })

/** Adds or removes ports or ranges ("5498", "8000-8100", "53/udp"). */
export const changePorts = (
  workspace: string,
  id: string,
  change: { add_ports: string[] } | { remove_ports: string[] },
) => patchService(workspace, id, change)

/** A port service's port is changed by publishing the same name again. */
export const changePort = (workspace: string, { machine_id, name, scope }: Service, port: number) =>
  publishService(workspace, { name, kind: "port", scope, port, ...(scope !== "all_machines" && { machine_id }) })

export const unpublishService = (workspace: string, id: string) =>
  apiAction(`services/${enc(id)}${at(workspace)}`, { method: "DELETE" })

export const wakeService = (workspace: string, id: string) =>
  apiAction(`services/${enc(id)}/wake${at(workspace)}`, { method: "POST" })

export const subnetHostPageSize = 50

/** One page of the hosts of a published subnet that have an address; `scanning`: the first ones are about to appear. */
export const subnetHostsQuery = (workspace: string, id: string, q: string, page: number, scanning = false) =>
  queryOptions({
    queryKey: ["services", workspace, "hosts", id, q, page],
    queryFn: ({ signal }) =>
      api<Data<"/v1/services/{service_id}/hosts">>(
        `services/${enc(id)}/hosts?${new URLSearchParams({
          workspace,
          ...(q && { q }),
          limit: String(subnetHostPageSize),
          offset: String((page - 1) * subnetHostPageSize),
        })}`,
        { signal },
      ),
    // Another subnet's hosts are never a placeholder for this one's.
    placeholderData: (previous, query) => (query?.queryKey[3] === id ? previous : undefined),
    refetchInterval: ({ state: { data } }) => subnetHostsPoll(data?.items, scanning),
  })

/** Gives one host of a subnet an address, for a host the scan does not see. */
export const addSubnetHost = (workspace: string, id: string, ip: string) =>
  api<SubnetHost>(`services/${enc(id)}/hosts${at(workspace)}`, {
    method: "POST",
    headers: json,
    body: JSON.stringify({ ip }),
  })

/** Re-read every two seconds while a scan is running; a finished scan stays as it is. */
export const discoveredQuery = (machineId: string) =>
  queryOptions({
    queryKey: queryKeys.discovered(machineId),
    queryFn: ({ signal }) => api<Schemas["MachineDiscovery"]>(`machines/${enc(machineId)}/discovered`, { signal }),
    refetchInterval: (query) => (query.state.data?.state === "pending" ? 2_000 : false),
  })

/** `warm`: the machine greets every address of its network first, so quiet hosts answer too. */
export const scanMachine = (machineId: string) =>
  apiAction(`machines/${enc(machineId)}/discover`, {
    method: "POST",
    headers: json,
    body: JSON.stringify({ warm: true }),
  })

export const setExitNode = (machineId: string, offered: boolean) =>
  api<{ offered: boolean }>(`machines/${enc(machineId)}/exit-node`, {
    method: "PUT",
    headers: json,
    body: JSON.stringify({ offered }),
  })

/** `?service=` of an exit node's row, beside the services' own ids. */
export const exitId = (machineId: string) => `exit:${machineId}`

/** Every machine list in this browser says it at once, so the Services table and its count need no new read. */
export const exitNodeChanged = (client: QueryClient, id: string, offered: boolean) => {
  const changed = (machine: Machine) => (machine.id === id ? { ...machine, exit_node_offered: offered } : machine)
  client.setQueriesData<Machine | { items: Machine[] }>({ queryKey: ["machines"] }, (data) => {
    if (!data || typeof data !== "object") return data
    if ("items" in data && Array.isArray(data.items)) return { ...data, items: data.items.map(changed) }
    return "id" in data ? changed(data) : data
  })
}

export const frontDeskQuery = (machineId: string) =>
  queryOptions({
    queryKey: ["front-desk", machineId],
    queryFn: ({ signal }) => api<FrontDesk>(`machines/${enc(machineId)}/front-desk`, { signal }),
  })

export const saveFrontDesk = (machineId: string, desk: FrontDesk) =>
  api<FrontDesk>(`machines/${enc(machineId)}/front-desk`, { method: "PUT", headers: json, body: JSON.stringify(desk) })

/** One lowercase DNS label that is not a number (the server's rule). */
export const serviceNamePattern = /^(?!\d+$)[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$/

export const validPort = (value: number) => Number.isInteger(value) && value >= 1 && value <= 65535

/**
 * "22, 80, 53/udp, 8000-8100" as the server stores it ("22,80,8000-8100,53/udp": TCP then UDP, sorted, merged, at most
 * 32 ranges), or undefined when it isn't a list of ports.
 */
export function canonicalPorts(text: string): string | undefined {
  const ranges: { udp: boolean; from: number; to: number }[] = []
  for (const part of text.split(",")) {
    const match = /^\s*(\d{1,5})\s*(?:-\s*(\d{1,5}))?(\/udp)?\s*$/i.exec(part)
    if (!match) return undefined
    const from = Number(match[1])
    const to = match[2] === undefined ? from : Number(match[2])
    if (!validPort(from) || !validPort(to) || from > to) return undefined
    ranges.push({ udp: Boolean(match[3]), from, to })
  }
  ranges.sort((a, b) => Number(a.udp) - Number(b.udp) || a.from - b.from)
  const merged: typeof ranges = []
  for (const range of ranges) {
    const last = merged.at(-1)
    if (last?.udp === range.udp && range.from <= last.to + 1) last.to = Math.max(last.to, range.to)
    else merged.push({ ...range })
  }
  if (merged.length === 0 || merged.length > 32) return undefined
  return merged.map(({ udp, from, to }) => `${from === to ? from : `${from}-${to}`}${udp ? "/udp" : ""}`).join(",")
}

/** What is wrong with ports typed to add to a service, or undefined when they can be added (or nothing is typed). */
export function addPortsProblem(text: string, existing?: string): string | undefined {
  if (!text.trim()) return undefined
  const added = canonicalPorts(text)
  if (!added) return "Use ports from 1 to 65535, like 8096 or 53/udp."
  const current = existing ? canonicalPorts(existing) : undefined
  if (current && canonicalPorts(`${current},${added}`) === current) return "Already in the list."
  return undefined
}

const ipv4 = /^\d{1,3}(\.\d{1,3}){3}$/

/** What is wrong with a host or range, in the words the server uses; the server still decides what is refused. */
export function targetProblem(kind: "host" | "subnet", target: string): string | undefined {
  if (!target) return undefined
  if (kind === "subnet") {
    const [address, bits, ...extra] = target.split("/")
    const length = Number(bits)
    const v6 = address.includes(":")
    const shaped = (v6 ? /^[0-9a-f:]+$/i.test(address) : ipv4.test(address)) && bits !== undefined && !extra.length
    return shaped && Number.isInteger(length) && (v6 ? length >= 48 && length <= 128 : length >= 16 && length <= 32)
      ? undefined
      : "Use a range like 192.168.1.0/24. IPv4 from /16, IPv6 from /48."
  }
  if (/\.(local|lan)$/i.test(target) || (!target.includes(".") && !target.includes(":")))
    return "Use an IP address or a full DNS name. Single names, .local and .lan don’t work."
  return undefined
}

/** A service name made of a name hint ("Office Printer.local" → "office-printer"), or "". */
function hintLabel(hint: string): string {
  const label = hint
    .toLowerCase()
    .split(".")[0]
    .replace(/[^a-z0-9]+/g, "-")
    .slice(0, 63)
    .replace(/^-+|-+$/g, "")
  return serviceNamePattern.test(label) ? label : ""
}

/**
 * The name something gets when none is typed, as `pb service publish` names it (shared/machineservices DefaultName): the
 * first hint that makes a name, else host-20 for 192.168.1.20 and net-192-168-1-0-24 for a subnet.
 */
export function defaultName(kind: "host" | "subnet", target: string, hints: string[] = []): string {
  const hinted = hints.map(hintLabel).find(Boolean)
  if (hinted) return hinted
  if (kind === "subnet") return hintLabel(`net-${target.replace(/[.:/]+/g, "-")}`)
  if (ipv4.test(target)) return `host-${Number(target.split(".")[3])}`
  if (target.includes(":")) return `host-${target.split(":").at(-1) || "0"}`
  return hintLabel(target)
}

/** What usually listens on a port no other app is known for; `app-3000` for the rest. */
const usualApps: Record<number, string> = {
  22: "ssh",
  80: "web",
  443: "web",
  445: "smb",
  1883: "mqtt",
  2283: "immich",
  3306: "mysql",
  3389: "rdp",
  5432: "postgres",
  5900: "vnc",
  6379: "redis",
  8096: "jellyfin",
  8123: "home-assistant",
  8384: "syncthing",
  11434: "ollama",
  27017: "mongodb",
  32400: "plex",
}
export const usualApp = (port: number): string | undefined => usualApps[port]
export const defaultAppName = (port: number) => usualApp(port) ?? `app-${port}`

/** The listening TCP ports to offer, once each: the apps known by their port first. */
export const listeningPorts = (services: { port: number }[]): number[] =>
  [...new Set(services.map(({ port }) => port))].sort((a, b) => Number(!usualApp(a)) - Number(!usualApp(b)) || a - b)

/** What a found host is called in a list: its own name, else its maker, else nothing (its LAN address is shown). */
export const neighborName = (neighbor: Neighbor) =>
  neighbor.names.map((name) => name.replace(/\.(local|lan)\.?$/i, "")).find(Boolean) ?? neighbor.vendor

/** The ports a found host announced for itself, as a port list ("22,5683/udp"); empty when it announced none. */
export const neighborPorts = (neighbor: Neighbor) =>
  canonicalPorts(
    neighbor.mdns_services.map(({ type, port }) => `${port}${/\._udp\.?$/.test(type) ? "/udp" : ""}`).join(","),
  ) ?? ""

/** The /24s the found IPv4 hosts are in, fullest first: what "publish the whole subnet" offers. */
export function foundSubnets(neighbors: Neighbor[]): string[] {
  const counts = new Map<string, number>()
  for (const { ip } of neighbors) {
    if (!ipv4.test(ip)) continue
    const subnet = `${ip.split(".").slice(0, 3).join(".")}.0/24`
    counts.set(subnet, (counts.get(subnet) ?? 0) + 1)
  }
  return [...counts].sort((a, b) => b[1] - a[1]).map(([subnet]) => subnet)
}

/** `grafana.*.example.test` as people read it: every machine's own name goes in the middle. */
export const readableName = (fqdn: string) => fqdn.replace(".*.", ".<any machine>.")

/** The address a service gets, as the server names it (Service.fqdn). */
export const serviceAddress = (name: string, scope: ServiceScope, machine: string, domain: string) =>
  readableName([name, ...(scope === "top_level" ? [] : [scope === "machine" ? machine : "*"]), domain].join("."))

/** The browser address of a port or host: a name with HTTPS for what the 127.100 address opens. */
export const browserUrl = (service: Service): string | undefined =>
  service.kind === "subnet" || service.scope === "all_machines" ? undefined : `https://${service.fqdn}`

/** Any port of a host opens in a browser as `<port>.<name>.<machine>.<domain>`. */
export const openPortUrl = (service: Service, port: number): string | undefined =>
  service.kind === "host" && validPort(port) ? `https://${port}.${service.fqdn}` : undefined

/** What follows `<machine>` in a subnet's name: `office.homelab.example.test` → `homelab.example.test`. */
const machineDomain = (service: Service) => service.fqdn.slice(service.name.length + 1)

/** An address as the labels above its machine's name (shared/lanaddr HostLabels): IPv6 is one label of eight groups. */
function hostLabels(ip: string): string {
  if (!ip.includes(":")) return ip
  const [head, tail] = ip.split("::").map((half) => half.split(":").filter(Boolean))
  const groups = tail ? [...head, ...Array(8 - head.length - tail.length).fill("0"), ...tail] : head
  return groups.map((group) => group.padStart(4, "0")).join("-")
}

/** An address in a network's range to show as an example: its first ("192.168.31.0/24" → "192.168.31.1"). */
export function firstInRange(range: string | undefined): string | undefined {
  const [base] = (range ?? "").split("/")
  if (!base) return undefined
  if (base.includes(":")) return base.endsWith("::") ? `${base}1` : base
  return base.replace(/\d+$/, (last) => String(Number(last) + 1))
}

/** The name that opens a host service, or a host of a subnet (`<ip>.<machine>.<domain>`); ssh shows it through sshName. */
export const hostName = (service: Service, ip = "<ip>") =>
  service.kind === "subnet" ? `${hostLabels(ip)}.${machineDomain(service)}` : service.fqdn

/** How the access policy names a service, or undefined for a name of no single machine. */
export const policyTarget = (service: Service): string | undefined =>
  service.scope === "machine" && service.machine_alias ? `service:${service.machine_alias}/${service.name}` : undefined
