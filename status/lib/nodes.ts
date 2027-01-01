import { putSource } from "./hub.ts"
import { failureOver, reportFailure } from "./report.ts"
import { WORKER, type Catalog, type ComponentSpec, type Env, type StatusNode, type UnitSpec } from "./types.ts"

const MAX_NODES = 200
const ROLES = ["edge", "relay"]
const short = (v: unknown, max: number): v is string => typeof v === "string" && v.length > 0 && v.length <= max
const HOST = /^[A-Za-z0-9]([A-Za-z0-9.-]{0,251}[A-Za-z0-9])?$/ // a DNS name or an IPv4 address: never a URL, a path or credentials

/** A unit id for one role of one node as one vantage judges it: the Worker's TCP check is `relay:<id>`, the probe device's full check `<vantage>:relay:<id>` (tools/release/status_report.py node_checks builds the same id). */
export const nodeUnitId = (n: Pick<StatusNode, "role" | "id">, vantage = WORKER) =>
  `${vantage === WORKER ? "" : `${vantage}:`}${n.role}:${n.id}`

/** The server's answer, kept only when every node in it is well formed: a half-valid list must not drop components from the page. */
export function parseNodes(body: unknown): StatusNode[] | null {
  const list = (body as { data?: { nodes?: unknown } } | null)?.data?.nodes
  if (!Array.isArray(list) || list.length > MAX_NODES) return null
  const out: StatusNode[] = [],
    seen = new Set<string>()
  for (const n of list as Record<string, unknown>[]) {
    if (
      !n ||
      !short(n.id, 128) ||
      !ROLES.includes(n.role as string) ||
      !short(n.region, 63) ||
      !short(n.region_name, 128) ||
      typeof n.name !== "string" ||
      n.name.length > 128 ||
      !short(n.host, 253) ||
      !HOST.test(n.host) ||
      typeof n.tcp_port !== "number" ||
      !Number.isInteger(n.tcp_port) ||
      n.tcp_port < 1 ||
      n.tcp_port > 65535
    )
      return null
    if (seen.has(`${n.role}:${n.id}`)) continue
    seen.add(`${n.role}:${n.id}`)
    out.push({
      id: n.id,
      role: n.role as StatusNode["role"],
      region: n.region,
      region_name: n.region_name,
      name: n.name,
      host: n.host,
      tcp_port: n.tcp_port,
    })
  }
  return out
}

/** The nodes the server has not heard from: each of them is asked by name (lib/probe.ts). A malformed entry is dropped. */
export function parseQuiet(body: unknown): Set<string> {
  const list = (body as { data?: { quiet?: unknown } } | null)?.data?.quiet
  return new Set((Array.isArray(list) ? list : []).filter((n): n is string => short(n, 128)).slice(0, MAX_NODES))
}

/** The region's name as people read it. A region made by installing a node is named by its id ("europe", "us-west-1") until somebody renames it in the admin panel. */
export function regionName(id: string, name: string): string {
  if (name !== id) return name
  return id
    .split(/[-_]+/)
    .filter(Boolean)
    .map((w) => (w.length <= 2 ? w.toUpperCase() : w[0].toUpperCase() + w.slice(1)))
    .join(" ")
}

/** Fetch the managed node inventory once a minute; a failed fetch keeps the last list (the probes and the page go on with it). `stored`: the list as the database has it, so an unchanged one is not written again. `quiet`: the nodes the server has not heard from. */
export async function refreshNodes(
  env: Env,
  now = Date.now(),
  stored?: string,
): Promise<{ nodes: StatusNode[]; quiet: Set<string> } | null> {
  if (!env.STATUS_NODES_URL || !env.STATUS_NODES_TOKEN) return null // staging and the demo have no server
  try {
    const res = await fetch(env.STATUS_NODES_URL, {
      headers: { authorization: `Bearer ${env.STATUS_NODES_TOKEN}` },
      signal: AbortSignal.timeout(8000),
    })
    const body = res.ok ? await res.json().catch(() => null) : null,
      nodes = parseNodes(body)
    if (!nodes) throw new Error(res.ok ? "malformed inventory" : `status ${res.status}`)
    const list = JSON.stringify(nodes)
    await env.DB.batch([
      putSource(env.DB, "nodes", now, {}),
      ...(list === stored
        ? []
        : [
            env.DB.prepare(
              "INSERT INTO kv (k, v) VALUES ('nodes', ?) ON CONFLICT(k) DO UPDATE SET v = excluded.v",
            ).bind(list),
          ]),
    ])
    await failureOver("status-node-inventory")
    await failureOver("status-node-row") // the stored row was just rewritten
    return { nodes, quiet: parseQuiet(body) }
  } catch (e) {
    console.error("status node inventory", e instanceof Error ? e.message : e)
    await reportFailure("status-node-inventory", e)
    return null
  }
}

async function readNodes(stored: string | undefined): Promise<StatusNode[]> {
  if (stored === undefined) return []
  try {
    const nodes = parseNodes({ data: { nodes: JSON.parse(stored) } })
    if (nodes) return nodes
    throw new Error("malformed node inventory row")
  } catch (e) {
    // Every relay and edge unit vanishes from the page while this row is unreadable: the next inventory fetch rewrites it.
    await reportFailure("status-node-row", e)
    return []
  }
}

/** The nodes and devices the catalog is built from, in one read, with the node row as stored and the failures the reporter still has open (lib/report.ts). */
export async function loadInventory(
  db: D1Database,
): Promise<{ nodes: StatusNode[]; devices: string[]; stored: Map<string, string> }> {
  const stored = new Map(
    (
      await db
        .prepare(
          "SELECT k, v FROM kv WHERE k IN ('nodes', 'devices') UNION ALL SELECT k, v FROM kv WHERE k >= 'failing:' AND k < 'failing;'",
        )
        .all<{ k: string; v: string }>()
    ).results.map((r) => [r.k, r.v]),
  )
  return { nodes: await readNodes(stored.get("nodes")), devices: readDevices(stored.get("devices")), stored }
}
export const loadNodes = async (db: D1Database) => (await loadInventory(db)).nodes

/** In a unit's or node spec's `vantage`: every registered probe device. */
export const DEVICE = "@device"
/** A device's name is its vantage: it prefixes unit ids (`<device>:exec`) and its machines (`canary-<device>-a`, matched by prefix), so letters and digits only.
 * The reserved words are namespaces already: unit id prefixes (relay, edge, comp), the Worker's own alert log (status), a machine name (pair). install.sh and deploy.sh enforce the same rule. */
export const DEVICE_NAME = /^[a-z][a-z0-9]{0,23}$/
export const RESERVED_DEVICES = ["relay", "edge", "comp", "status", "pair", "cloudflare"]
export const validDevice = (n: unknown): n is string =>
  typeof n === "string" && DEVICE_NAME.test(n) && !RESERVED_DEVICES.includes(n)

/** The probe devices: every name in the PROBE_KEYS secret except the Worker's own vantage. Adding or removing a device is adding or removing its key. */
export function parseDevices(keys: string | undefined): string[] | null {
  try {
    return Object.keys(JSON.parse(keys ?? "{}") as object)
      .filter(validDevice)
      .sort()
  } catch {
    return null
  } // null: unreadable, the last list stays
}

/** Keep the device list in D1, like the node inventory: the catalog is read from the database everywhere. */
export async function refreshDevices(env: Env, stored?: string): Promise<string[] | null> {
  const devices = parseDevices(env.PROBE_KEYS)
  if (!env.PROBE_KEYS || !devices || JSON.stringify(devices) === stored) return devices
  try {
    await env.DB.prepare("INSERT INTO kv (k, v) VALUES ('devices', ?) ON CONFLICT(k) DO UPDATE SET v = excluded.v")
      .bind(JSON.stringify(devices))
      .run()
  } catch (e) {
    console.error("status device list", e instanceof Error ? e.message : e)
    await reportFailure("status-device-list", e)
  }
  return devices
}

function readDevices(stored: string | undefined): string[] {
  try {
    const names = JSON.parse(stored ?? "[]") as unknown
    return Array.isArray(names) ? names.filter(validDevice) : []
  } catch {
    return []
  }
}

/**
 * The static catalog with "@device" expanded to every registered device (each runs every check; its units are its own: `<device>:exec`, fed by the
 * `exec` it reports) plus one unit per listed node role, named by the node's region and name.
 */
export function withNodes(base: Catalog, nodes: StatusNode[], devices: string[] = []): Catalog {
  const each = (vantage: string) => (vantage === DEVICE ? devices : [vantage])
  return {
    ...base,
    vantages: [...base.vantages, ...devices.filter((d) => !base.vantages.includes(d))],
    components: base.components.map((c): ComponentSpec => {
      const fixed = c.units.flatMap((u): UnitSpec[] =>
        u.vantage === DEVICE
          ? devices.map((d) => ({ ...u, id: `${d}:${u.id}`, feed: u.id, vantage: d, device: d }))
          : [u],
      )
      const spec = c.nodes
      if (!spec) return { ...c, units: fixed }
      const mine = each(spec.vantage).flatMap((v) =>
        nodes
          .filter((n) => n.role === spec.role)
          .map((n): UnitSpec => {
            const region_name = regionName(n.region, n.region_name)
            return {
              id: nodeUnitId(n, v),
              name: `${region_name} · ${n.name || n.id}`,
              vantage: v,
              slowMs: spec.slowMs,
              host: { region: n.region, region_name },
              ...(spec.vantage === DEVICE ? { device: v } : {}),
            }
          }),
      )
      return { ...c, units: [...fixed, ...mine] }
    }),
  }
}
