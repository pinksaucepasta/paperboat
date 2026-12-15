import type { Catalog, ComponentSpec, Env, StatusNode, UnitSpec } from "./types.ts"

const MAX_NODES = 200
const ROLES = ["edge", "relay"]
const short = (v: unknown, max: number): v is string => typeof v === "string" && v.length > 0 && v.length <= max
const HOST = /^[A-Za-z0-9]([A-Za-z0-9.-]{0,251}[A-Za-z0-9])?$/ // a DNS name or an IPv4 address: never a URL, a path or credentials

/** A unit id for one role of one node. The probe hosts build the same id (tools/probe/status_report.py node_checks). */
export const nodeUnitId = (n: Pick<StatusNode, "role" | "id">) => `${n.role}:${n.id}`

/** The server's answer, kept only when every node in it is well formed: a half-valid list must not drop components from the page. */
export function parseNodes(body: unknown): StatusNode[] | null {
  const list = (body as { data?: { nodes?: unknown } } | null)?.data?.nodes
  if (!Array.isArray(list) || list.length > MAX_NODES) return null
  const out: StatusNode[] = [], seen = new Set<string>()
  for (const n of list as Record<string, unknown>[]) {
    if (!n || !short(n.id, 128) || !ROLES.includes(n.role as string) || !short(n.region, 63) || !short(n.region_name, 128) || typeof n.site !== "string" || n.site.length > 128 ||
        !short(n.host, 253) || !HOST.test(n.host) || typeof n.tcp_port !== "number" || !Number.isInteger(n.tcp_port) || n.tcp_port < 1 || n.tcp_port > 65535) return null
    if (seen.has(`${n.role}:${n.id}`)) continue
    seen.add(`${n.role}:${n.id}`)
    out.push({ id: n.id, role: n.role as StatusNode["role"], region: n.region, region_name: n.region_name, site: n.site, host: n.host, tcp_port: n.tcp_port })
  }
  return out
}

/** Fetch the managed node inventory once a minute and keep it in D1; a failed fetch keeps the last list (the probes and the page go on with it). */
export async function refreshNodes(env: Env): Promise<void> {
  if (!env.STATUS_NODES_URL || !env.STATUS_NODES_TOKEN) return // staging and the demo have no server
  try {
    const res = await fetch(env.STATUS_NODES_URL, { headers: { authorization: `Bearer ${env.STATUS_NODES_TOKEN}` }, signal: AbortSignal.timeout(8000) })
    const nodes = res.ok ? parseNodes(await res.json().catch(() => null)) : null
    if (!nodes) throw new Error(res.ok ? "malformed inventory" : `status ${res.status}`)
    await env.DB.prepare("INSERT INTO kv (k, v) VALUES ('nodes', ?) ON CONFLICT(k) DO UPDATE SET v = excluded.v").bind(JSON.stringify(nodes)).run()
  } catch (e) {
    console.error("status node inventory", e instanceof Error ? e.message : e)
  }
}

export async function loadNodes(db: D1Database): Promise<StatusNode[]> {
  const row = await db.prepare("SELECT v FROM kv WHERE k = 'nodes'").first<{ v: string }>()
  try { return row ? (parseNodes({ data: { nodes: JSON.parse(row.v) } }) ?? []) : [] } catch { return [] }
}

/** In a unit's vantage list: every probe device (config/components.ts). */
export const PROBES = "@probes"

/**
 * The static catalog with `@probes` expanded, plus one unit per listed node role named by the node's region and site label.
 * One probe device (outside every region it checks) judges every node, so no node is excluded from its own judge; `cloudflare`, the
 * Worker's own vantage (a TCP connect to each node, lib/probe.ts), is listed by name where wanted.
 */
export function withNodes(base: Catalog, nodes: StatusNode[]): Catalog {
  const probes = base.vantages.filter((v) => v !== "cloudflare")
  const expand = (vs: string[]) => vs.flatMap((v) => (v === PROBES ? probes : [v]))
  return {
    ...base,
    components: base.components.map((c): ComponentSpec => {
      const units = c.units.map((u) => ({ ...u, vantages: expand(u.vantages) }))
      const spec = c.nodes
      if (!spec) return { ...c, units }
      const mine: UnitSpec[] = nodes.filter((n) => n.role === spec.role).map((n) => ({
        id: nodeUnitId(n),
        name: `${n.region_name} · ${n.site || n.id}`,
        vantages: expand(spec.vantages),
        slowMs: spec.slowMs,
        host: { region: n.region, region_name: n.region_name },
      }))
      return { ...c, units: [...units, ...mine] }
    }),
  }
}
