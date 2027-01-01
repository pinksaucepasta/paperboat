/*
 * A machine, service or host has up to three addresses, shown under the same three names everywhere: Address (its name),
 * Computer IP (127.100.x.y) and App IP (100.127.x.y).
 */

import type { Machine } from "@/lib/api"
import type { Service } from "@/lib/services"

export const addressTips = {
  computer: "Works on computers running pb",
  phone: "Works in the Paperboat app with the VPN on",
}

/** The hover text of an IP shown without its label. */
export const computerTitle = `Computer IP. ${addressTips.computer}`
export const phoneTitle = `App IP. ${addressTips.phone}`

/**
 * Where the app with the VPN on reaches a 127.100.x.y address, a ":port" kept; nothing for any other address
 * (deviceAddress and serviceAddress in cli/appcore).
 */
export function phoneAddress(computer: string | undefined): string | undefined {
  const match = /^127\.100\.(\d{1,3})\.(\d{1,3})(:\d+)?$/.exec(computer ?? "")
  if (!match) return
  const [third, fourth] = [Number(match[1]), Number(match[2])]
  if (third < 1 || third > 255 || fourth < 1 || fourth > 254) return
  return `100.127.${third}.${fourth}${match[3] ?? ""}`
}

/** The addresses to copy, named; only those there are. */
const addressRows = (name: string | undefined, computer: string | undefined) =>
  [
    { label: "Address", address: name },
    { label: "Computer IP", address: computer },
    { label: "App IP", address: phoneAddress(computer) },
  ].flatMap(({ label, address }) => (address ? [{ label, address }] : []))

/** A machine's. Its name answers only where it has an IP: an app machine (a phone) has neither. */
export const machineAddressRows = (alias: string, ip: string | undefined, domain: string | undefined) =>
  ip ? addressRows(domain && `${alias}.${domain}`, ip) : []

/**
 * A service's: a host has an IP of its own, a port is at its machine's IP. A network and a port on every machine have no
 * one address.
 */
export function serviceAddressRows(
  service: Pick<Service, "kind" | "scope" | "fqdn" | "port" | "address">,
  machineIp?: string,
) {
  if (service.kind === "subnet" || service.scope === "all_machines") return []
  const port = machineIp && service.port ? `${machineIp}:${service.port}` : undefined
  return addressRows(service.fqdn, service.kind === "host" ? service.address : port)
}

/** The IP address a list shows under a service's name. A port is at its machine's: `here` on that machine's own page. */
export function serviceAddress(
  service: Pick<Service, "kind" | "port" | "address" | "machine_id">,
  machines?: Pick<Machine, "id" | "assigned_ip">[],
  here?: Pick<Machine, "assigned_ip">,
) {
  if (service.kind === "subnet") return
  if (service.address || service.kind !== "port") return service.address
  const ip = (here ?? machines?.find((each) => each.id === service.machine_id))?.assigned_ip
  return ip && `${ip}:${service.port}`
}
