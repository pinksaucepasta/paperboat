/*
 * Domains somebody adds and points here with DNS records, each for one purpose. Tunnels: verified once by its
 * _acme-challenge CNAME; then any name one level under it can be used by tunnels, with HTTPS from the domain's one
 * wildcard certificate. Private: machine names answer under it, on a workspace's own computers and phones only; there is
 * no public certificate. The console has a workspace's domains, the admin panel the private ones of every workspace.
 */

export type DomainRecord = {
  type: string
  name: string
  value: string
  purpose: string
  record_status: "verified" | "wrong_address" | "missing" | "pending" | "not_checked" | "root_cname"
  observed_values: string[]
  apex_note?: string
  note?: string
}

export type Domain = {
  id: string
  hostname: string
  purpose: "tunnels" | "private"
  state: "pending_dns" | "verified" | "failed"
  /** The admin's domain that is shown to workspaces without one of their own. */
  default?: boolean
  records: DomainRecord[]
  dns_health: "healthy" | "wrong_address" | "missing" | "checking"
  routing_note?: string
  dns_failure?: { code: string; message: string }
  last_checked_at?: string
  certificate: { state: string; expires_at?: string; failure?: { code: string; message: string } }
  used_by: { kind: string; id: string; name: string; hostname: string }[]
  used_by_others: number
}

/** Where the domain list reads and writes: the app's own API behind it. */
export type Domains = {
  manage: boolean
  /** What a domain can be added for, the usual one first. */
  purposes: Domain["purpose"][]
  list: { data?: Domain[]; error: Error | null; isPending: boolean; isError: boolean; refetch: () => unknown }
  /** The zone at the DNS provider that holds a name: undefined while the app looks it up, null when it is not known. */
  useZone: (name: string) => string | null | undefined
  add: (hostname: string, purpose: Domain["purpose"]) => Promise<Domain>
  check: (id: string) => Promise<unknown>
  remove: (id: string) => Promise<unknown>
  /** Reads the list again after a change. */
  refresh: () => Promise<unknown>
  /** The server's own domain, always listed first, and picking which one is shown ("" is the server's own). */
  server?: { hostname: string; makeDefault: (id: string) => Promise<unknown> }
}

/** How often to read the list: fast while DNS or a certificate is on its way, slow once everything is settled. A region's record is looked up every 30 s while somebody reads the list without it. */
export function domainsRefresh(domains: Domain[] | undefined) {
  const settling = (domain: Domain) =>
    domain.state === "pending_dns" || domain.certificate.state === "pending" || domainStatus(domain).tone === "wait"
  const lacksRegion = (domain: Domain) =>
    domain.records.some((record) => record.purpose === "region_routing" && record.record_status !== "verified")
  return domains?.some(settling) ? 5_000 : domains?.some(lacksRegion) ? 30_000 : 60_000
}

/** Whether `hostname` (or a wildcard of it) is `domain` or under it. */
export const isUnder = (hostname: string, domain: string) => {
  const host = hostname.replace(/^\*\./, "")
  return host === domain || host.endsWith(`.${domain}`)
}

/** A domain as people type it: lowercase, no scheme, no trailing dot. */
export const cleanDomain = (value: string) =>
  value
    .trim()
    .toLowerCase()
    .replace(/^[a-z]+:\/\//, "")
    .replace(/\/.*$/, "")
    .replace(/^\.+|\.+$/g, "")

export const domainPattern = /^([a-z0-9]([a-z0-9-]*[a-z0-9])?\.)+[a-z]{2,}$/

export type Tone = "ok" | "wait" | "bad"

/** Whether a certificate with this end still serves. */
export const stillValid = (ends: string | undefined) => Boolean(ends && Date.parse(ends) > Date.now())

/** A domain's state in a few words: DNS first, then the certificate. */
export function domainStatus(domain: Domain): { tone: Tone; label: string } {
  const waiting = domain.purpose === "private" ? "Being checked" : "Waiting for DNS"
  if (domain.state === "failed") return { tone: "bad", label: "DNS record not found" }
  if (domain.state === "pending_dns")
    return domain.dns_failure?.code === "wrong_record"
      ? { tone: "bad", label: "DNS record points elsewhere" }
      : { tone: "wait", label: waiting }
  const names = domain.records.find((record) => record.purpose === "private_access")?.record_status
  if (names === "wrong_address") return { tone: "bad", label: "DNS record points elsewhere" }
  if (names && names !== "verified") return { tone: "wait", label: waiting }
  if (domain.dns_health === "wrong_address") return { tone: "bad", label: "DNS record points elsewhere" }
  if (domain.dns_health === "missing") return { tone: "bad", label: "DNS record missing" }
  if (domain.dns_health === "checking") return { tone: "wait", label: waiting }
  const { state, failure, expires_at } = domain.certificate
  if (failure && stillValid(expires_at)) return { tone: "bad", label: "Renewal failed" }
  if (state === "failed" || (failure && expires_at)) return { tone: "bad", label: "Certificate failed" }
  if (domain.certificate.state === "pending") return { tone: "wait", label: "Getting a certificate" }
  return { tone: "ok", label: domain.purpose === "private" ? "Works" : "Ready" }
}

/** A record's name as a DNS provider asks for it: relative to the zone, "@" for the zone itself; whole without a zone. */
export function recordName(name: string, zone?: string | null): string {
  if (name === zone) return "@"
  return zone && name.endsWith(`.${zone}`) ? name.slice(0, -zone.length - 1) : name
}
