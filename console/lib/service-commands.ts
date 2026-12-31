/*
 * What people run against a published host, by the ports it has. The same entries, in the same order, as serviceClients
 * and webServicePorts in cli/cmd/pb/service_target.go (lib/services.test.ts compares them): change them together.
 */

/** Ready-made commands for well-known ports; %a is the address. */
export const serviceClients: { port: number; command: string }[] = [
  { port: 22, command: "ssh user@%a" },
  { port: 5432, command: "psql -h %a -U postgres" },
  { port: 3306, command: "mysql -h %a -u root -p" },
  { port: 6379, command: "redis-cli -h %a" },
  { port: 27017, command: "mongosh mongodb://%a" },
  { port: 445, command: "open smb://%a" },
  { port: 3389, command: "open rdp://%a" },
  { port: 5900, command: "open vnc://%a" },
  { port: 1883, command: "mosquitto_sub -h %a -t '#'" },
]

/** Ports that open in a browser. */
export const webServicePorts = [80, 443, 3000, 5000, 5001, 8000, 8080, 8123, 8443, 8888, 9000, 32400]
const httpsPorts = [443, 5001, 8443]

/** What a web port speaks by convention. */
export const webScheme = (port: number) => (httpsPorts.includes(port) ? "https" : "http")

export type Connect = {
  port: number
  /** What is copied: a command, or for "open …" the address alone (`open` exists only on a Mac). */
  text: string
  /** Set when a browser opens it. */
  href?: string
}

/** A service's ports in the API: [22, 80, "8000-8100", "53/udp"]. */
export type ServicePorts = (number | string)[]

/** The commands and links for an address, by its ports ([22, 80, "8000-8100", "53/udp"]); UDP ports have none. */
export function connectLines(address: string, ports: ServicePorts | undefined): Connect[] {
  return [
    ...serviceClients
      .filter(({ port }) => hasPort(ports, port))
      .map(({ port, command }) => ({ port, text: command.replace("%a", address).replace(/^open /, "") })),
    ...webServicePorts
      .filter((port) => hasPort(ports, port))
      .map((port) => {
        const href = `${webScheme(port)}://${address}:${port}`
        return { port, text: href, href }
      }),
  ]
}

/** The list as text entries: single ports and ranges ("22", "8000-8100", "53/udp"). */
export const portEntries = (ports: ServicePorts | undefined) => (ports ?? []).map(String)

/** The one TCP port of a list that has no other. */
export const onlyPort = (ports: ServicePorts | undefined) =>
  ports?.length === 1 && typeof ports[0] === "number" ? ports[0] : undefined

/** Whether the list has the TCP port. */
export const hasPort = (ports: ServicePorts | undefined, port: number) =>
  portEntries(ports).some((range) => {
    if (range.endsWith("/udp")) return false
    const [from, to = from] = range.split("-").map(Number)
    return port >= from && port <= to
  })

/** A host's ports as a row shows them; more: the device has more open than are listed. */
export const portsText = (ports: ServicePorts | undefined, checking: boolean, more?: boolean) =>
  ([...portEntries(ports), ...(checking ? ["checking…"] : [])].join(", ") || "No ports yet") + (more ? " and more" : "")
