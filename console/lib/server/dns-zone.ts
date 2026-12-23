import { Resolver } from "node:dns/promises"
import { domainPattern } from "@/lib/domains"
import { controlPlaneFetch } from "@/lib/server/control-plane"

/**
 * The DNS zone a domain's records go in: the domain as it is managed at the DNS provider, which wants record names relative
 * to it. Only signed-in people may ask, so this is no open DNS lookup.
 */
export async function dnsZone(request: Request): Promise<Response> {
  const domain = new URL(request.url).searchParams.get("domain")?.toLowerCase() ?? ""
  if (domain.length > 253 || !domainPattern.test(domain))
    return problem(400, "invalid_domain", "Enter a domain like example.com.")
  const me = await controlPlaneFetch("/v1/me", {
    headers: { accept: "application/json", cookie: request.headers.get("cookie") ?? "" },
    signal: AbortSignal.timeout(5_000),
  }).catch(() => undefined)
  if (me?.status === 401) return problem(401, "unauthenticated", "Authentication is required.")
  if (!me?.ok) return problem(503, "unavailable", "Paperboat is temporarily unavailable.")
  const resolver = new Resolver({ timeout: 2_000, tries: 2 })
  // cancel ends the lookup in flight, which ends the walk.
  const deadline = setTimeout(() => resolver.cancel(), 4_000)
  const zone = await findZone(domain, (name) => resolver.resolveSoa(name)).finally(() => clearTimeout(deadline))
  return Response.json({ data: { zone } }, { headers: { "cache-control": "no-store" } })
}

/** Names looked at for one domain: more labels than a real one has. */
const maxNames = 10

/** The first name from `domain` upwards that has an SOA record; undefined when DNS does not say. */
export async function findZone(domain: string, soa: (name: string) => Promise<unknown>): Promise<string | undefined> {
  const labels = domain.split(".")
  for (let index = 0; index < Math.min(labels.length - 1, maxNames); index++) {
    const candidate = labels.slice(index).join(".")
    try {
      await soa(candidate)
      return candidate
    } catch (error) {
      const code = (error as NodeJS.ErrnoException).code
      // Only "there is none here" leads to the parent: a lookup that failed proves nothing about this name.
      if (code !== "ENOTFOUND" && code !== "ENODATA") return undefined
    }
  }
}

function problem(status: number, code: string, message: string): Response {
  return Response.json({ error: { code, message } }, { status, headers: { "cache-control": "no-store" } })
}
