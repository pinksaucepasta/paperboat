"use client"

import { queryOptions } from "@tanstack/react-query"
import { api, apiAction, type Data, type Machine } from "@/lib/api"

/*
 * Services (GET/POST /v1/services): a name on a machine that points at one of its own ports, a host on its
 * network, or a whole network range. A name never grants access; reach comes from the access policy.
 * The response types are written here from the build contract (section 2) until the generated schema has them.
 */

export type ServiceKind = "port" | "host" | "subnet"
export type ServiceScope = "machine" | "all_machines" | "top_level"

export type Service = {
  id: string
  machine_id: string
  machine_alias: string
  name: string
  fqdn: string
  kind: ServiceKind
  scope: ServiceScope
  port?: number
  target?: string
  ports?: string
  address?: string
  mac?: string
  created_by: { id: string; display_name: string }
  created_at: string
  shadowed: boolean
  can_manage: boolean
  reachable_by_you: boolean
}

export type Neighbor = {
  ip: string
  mac?: string
  vendor?: string
  names: string[]
  sources: ("arp" | "mdns")[]
  mdns_services: { type: string; port: number }[]
  published_service_id?: string
  last_seen: string
}

export type Discovered = {
  state: "pending" | "done" | "failed"
  requested_at?: string
  finished_at?: string
  error?: string
  warm: boolean
  items: Neighbor[]
}

export type FrontDesk = Data<"/v1/machines/{machine_id}/front-desk">

export type ServicePublish = {
  /** Left out for a port name that covers every machine. */
  machine_id?: string
  name: string
  kind: ServiceKind
  port?: number
  target?: string
  ports?: string
  scope?: ServiceScope
}

const json = { "content-type": "application/json" }
const enc = encodeURIComponent

export const servicesQuery = (machineId?: string) =>
  queryOptions({
    queryKey: ["services", machineId ?? "all"],
    queryFn: async ({ signal }) =>
      (await api<{ items: Service[] }>(`services${machineId ? `?machine_id=${enc(machineId)}` : ""}`, { signal })).items,
  })

export const publishService = (body: ServicePublish) =>
  api<Service>("services", { method: "POST", headers: json, body: JSON.stringify(body) })

export const renameService = (id: string, name: string) =>
  api<Service>(`services/${enc(id)}`, { method: "PATCH", headers: json, body: JSON.stringify({ name }) })

export const unpublishService = (id: string) => apiAction(`services/${enc(id)}`, { method: "DELETE" })

export const wakeService = (id: string) => apiAction(`services/${enc(id)}/wake`, { method: "POST" })

/** Re-read every two seconds while a scan is running; a finished scan stays as it is. */
export const discoveredQuery = (machineId: string) =>
  queryOptions({
    queryKey: ["services", "discovered", machineId],
    queryFn: ({ signal }) => api<Discovered>(`machines/${enc(machineId)}/discovered`, { signal }),
    refetchInterval: (query) => (query.state.data?.state === "pending" ? 2_000 : false),
  })

export const scanMachine = (machineId: string) =>
  apiAction(`machines/${enc(machineId)}/discover`, {
    method: "POST",
    headers: json,
    body: JSON.stringify({ warm: false }),
  })

export const setExitNode = (machineId: string, offered: boolean) =>
  api<{ offered: boolean }>(`machines/${enc(machineId)}/exit-node`, {
    method: "PUT",
    headers: json,
    body: JSON.stringify({ offered }),
  })

/** Whether the machine offers itself as an exit node (the machine record carries it). */
export const exitOffered = (machine: Machine) => (machine as Machine & { exit_node_offered?: boolean }).exit_node_offered === true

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

/** The name as people type it into a browser: `<name>.<machine>.<domain>`, or `<name>.<domain>` at the top level. */
export function serviceAddress(scope: ServiceScope, name: string, machineAlias: string | undefined, domain: string) {
  return scope === "top_level" ? `${name}.${domain}` : `${name}.${machineAlias ?? "<machine>"}.${domain}`
}

/**
 * "22, 80, 8000-8100" as the server stores it ("22,80,8000-8100": sorted, merged, at most 32 ranges), or
 * undefined when it isn't a list of ports.
 */
export function canonicalPorts(text: string): string | undefined {
  const ranges: [number, number][] = []
  for (const part of text.split(",")) {
    const match = /^\s*(\d{1,5})\s*(?:-\s*(\d{1,5}))?\s*$/.exec(part)
    if (!match) return undefined
    const from = Number(match[1])
    const to = match[2] === undefined ? from : Number(match[2])
    if (!validPort(from) || !validPort(to) || from > to) return undefined
    ranges.push([from, to])
  }
  ranges.sort((a, b) => a[0] - b[0])
  const merged: [number, number][] = []
  for (const range of ranges) {
    const last = merged.at(-1)
    if (last && range[0] <= last[1] + 1) last[1] = Math.max(last[1], range[1])
    else merged.push([...range])
  }
  if (merged.length === 0 || merged.length > 32) return undefined
  return merged.map(([from, to]) => (from === to ? String(from) : `${from}-${to}`)).join(",")
}

const hasPort = (ports: string, port: number) =>
  ports === "all" ||
  ports.split(",").some((range) => {
    const [from, to = from] = range.split("-").map(Number)
    return port >= from && port <= to
  })

/** Whether the service answers on this port (a port service has exactly one). */
export const servesPort = (service: Service, port: number) =>
  service.kind === "port" ? service.port === port : hasPort(service.ports ?? "", port)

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
    return "Use an IP address or a full host name. Names ending in .local or .lan don’t work."
  return undefined
}

/** A DNS label from a host name hint, or `host-<last octet>` for an address with none. */
export function defaultName(neighbor: Neighbor): string {
  const hint = neighbor.names[0]?.split(".")[0] ?? ""
  const label = hint
    .toLowerCase()
    .replace(/[^a-z0-9-]+/g, "-")
    .replace(/^-+|-+$/g, "")
    .slice(0, 63)
  if (serviceNamePattern.test(label)) return label
  return `host-${neighbor.ip.split(".").at(-1) ?? "1"}`
}

/** The ports a neighbor announced for itself, ready to publish; all ports when it announced none. */
export const neighborPorts = (neighbor: Neighbor) =>
  canonicalPorts(neighbor.mdns_services.map((service) => service.port).join(",")) ?? "all"

/** A browser address for services that serve web pages; undefined for ranges and anything else. */
export function openUrl(service: Service): string | undefined {
  if (service.kind === "subnet") return undefined
  // "All ports" opens as plain http: the browser can't know which of them speaks https.
  if (service.ports === "all") return `http://${service.fqdn}`
  if (servesPort(service, 443)) return `https://${service.fqdn}`
  if (service.kind === "port" ? service.port !== 22 : servesPort(service, 80)) return `http://${service.fqdn}`
  return undefined
}

export const sshCommand = (service: Service): string | undefined =>
  service.kind !== "subnet" && servesPort(service, 22) ? `ssh ${service.fqdn}` : undefined
