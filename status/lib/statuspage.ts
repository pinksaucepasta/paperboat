import { reportFailure } from "./report.ts"
import { readSnapshot } from "./store.ts"
import type { Incident, Maintenance, PublicComponent, Snapshot, UptimeDay } from "./types.ts"

// Atlassian Statuspage's public v2 API (https://developer.statuspage.io/), read-only, so the tools that already read
// githubstatus.com or cloudflarestatus.com read this page unchanged. test/statuspage.test.ts holds the shape against a recorded githubstatus response.
// Mapping: our components are Statuspage components (one with regions is a group of them), our incidents are incidents, our maintenance windows are scheduled maintenances.

const LIMIT = 50 // Statuspage lists the latest 50 incidents and maintenances
const CORS = { "access-control-allow-origin": "*", "access-control-allow-methods": "GET, HEAD, OPTIONS" }
const iso = (ms: number) => new Date(ms).toISOString()

const STATUS: Record<Exclude<PublicComponent["state"], "new">, string> = {
  operational: "operational",
  degraded: "degraded_performance",
  major: "major_outage",
  maintenance: "under_maintenance",
  delayed: "degraded_performance", // no result yet: never "operational"
}
const INDICATOR_TEXT = {
  none: "All Systems Operational",
  minor: "Minor Service Outage",
  major: "Partial System Outage",
  critical: "Major System Outage",
  maintenance: "Service Under Maintenance",
}

/** none | minor | major | critical (every component down) | maintenance, from the components' states; an open incident is at least minor. */
export function indicator(states: string[], incidentOpen: boolean): keyof typeof INDICATOR_TEXT {
  if (states.includes("major")) return states.every((s) => s === "major") ? "critical" : "major"
  if (incidentOpen || states.includes("degraded") || states.includes("delayed")) return "minor"
  return states.includes("maintenance") ? "maintenance" : "none"
}

export function bodies(snap: Snapshot, origin: string, now: number) {
  const page = { id: "paperboat", name: "Paperboat", url: origin, time_zone: "Etc/UTC", updated_at: iso(snap.at) }
  const comps = snap.public.components.flatMap((c) => (c.state === "new" ? [] : [{ ...c, state: c.state }])) // a component still collecting data is not published yet
  const entry = (
    c: { id: string; name: string; state: keyof typeof STATUS },
    at: { days: UptimeDay[]; since: number },
    position: number,
    description: string | null,
    group_id: string | null,
    group: boolean,
  ) => ({
    id: c.id,
    name: c.name,
    status: STATUS[c.state],
    created_at: iso(at.days.length ? Date.parse(at.days[0].day) : at.since),
    updated_at: iso(at.since),
    position,
    description,
    showcase: true,
    start_date: null,
    group_id,
    page_id: page.id,
    group,
    only_show_if_degraded: false,
  })
  // A component with regions is a group, as Statuspage has it: the group, then its regions with group_id, numbered within it.
  const byId = new Map<string, ReturnType<typeof entry>>()
  const components = comps.flatMap((c, i) => {
    const regions = c.units.flatMap((u) =>
      u.days && u.state !== "new" ? [{ ...u, state: u.state, days: u.days }] : [],
    )
    const own = entry(c, c, i + 1, c.note, null, regions.length > 0)
    byId.set(c.id, own)
    const children = regions.map((r, n) => entry(r, { days: r.days, since: r.since! }, n + 1, null, c.id, false))
    return [children.length ? { ...own, components: children.map((r) => r.id) } : own, ...children]
  })
  const mine = (ids: string[]) => ids.flatMap((id) => byId.get(id) ?? [])

  const incident = (i: Incident) => {
    const affected = mine(i.components)
    const status = (c: ReturnType<typeof entry>) => (i.resolved === null ? c.status : "operational")
    const monitoring = i.updates.filter((u) => u.status === "monitoring").map((u) => u.ts)
    return {
      id: i.id,
      name: i.title,
      status: i.status,
      created_at: iso(i.created),
      updated_at: iso(i.updated),
      monitoring_at: monitoring.length ? iso(Math.min(...monitoring)) : null,
      resolved_at: i.resolved === null ? null : iso(i.resolved),
      impact: i.impact,
      shortlink: `${origin}/incidents/${i.id}`,
      started_at: iso(i.created),
      page_id: page.id,
      incident_updates: i.updates.map((u) => ({
        id: `${i.id}-${u.ts}`,
        status: u.status,
        body: u.body,
        incident_id: i.id,
        created_at: iso(u.ts),
        updated_at: iso(u.ts),
        display_at: iso(u.ts),
        affected_components: affected.map((c) => ({
          code: c.id,
          name: c.name,
          old_status: status(c),
          new_status: status(c),
        })),
        deliver_notifications: true,
        custom_tweet: null,
        tweet_id: null,
      })),
      components: affected,
      reminder_intervals: null,
    }
  }
  const incidents = snap.public.incidents.slice(0, LIMIT).map((i) => incident(i))

  const maintenance = (m: Maintenance) => {
    const status = now < m.starts ? "scheduled" : now < m.ends ? "in_progress" : "completed"
    const affected = mine(m.components)
    const at = (ms: number, s: string, body: string) => ({
      id: `${m.id}-${s}`,
      status: s,
      body,
      incident_id: m.id,
      created_at: iso(ms),
      updated_at: iso(ms),
      display_at: iso(ms),
      affected_components: affected.map((c) => ({
        code: c.id,
        name: c.name,
        old_status: "operational",
        new_status: s === "in_progress" ? "under_maintenance" : "operational",
      })),
      deliver_notifications: true,
      custom_tweet: null,
      tweet_id: null,
    })
    const updates = [at(m.created, "scheduled", m.body || m.title)]
    if (status !== "scheduled") updates.unshift(at(m.starts, "in_progress", "Maintenance is currently in progress."))
    if (status === "completed") updates.unshift(at(m.ends, "completed", "The maintenance has been completed."))
    return {
      id: m.id,
      name: m.title,
      status,
      created_at: iso(m.created),
      updated_at: updates[0].updated_at,
      monitoring_at: null,
      resolved_at: status === "completed" ? iso(m.ends) : null,
      impact: "maintenance",
      shortlink: origin,
      started_at: iso(m.created),
      page_id: page.id,
      incident_updates: updates,
      components: affected,
      scheduled_for: iso(m.starts),
      scheduled_until: iso(m.ends),
    }
  }
  const all = [...snap.public.maintenance]
    .reverse()
    .slice(0, LIMIT)
    .map((m) => maintenance(m))
  const live = snap.public.maintenance.map((m) => maintenance(m))
  const upcoming = live.filter((m) => m.status === "scheduled")
  const active = live.filter((m) => m.status === "in_progress")
  const unresolved = incidents.filter((i) => i.resolved_at === null)
  const ind = indicator(
    comps.map((c) => c.state),
    unresolved.length > 0,
  )
  const status = { indicator: ind, description: INDICATOR_TEXT[ind] }

  return {
    "/api/v2/summary.json": { page, components, incidents: unresolved, scheduled_maintenances: upcoming, status },
    "/api/v2/status.json": { page, status },
    "/api/v2/components.json": { page, components },
    "/api/v2/incidents.json": { page, incidents },
    "/api/v2/incidents/unresolved.json": { page, incidents: unresolved },
    "/api/v2/scheduled-maintenances.json": { page, scheduled_maintenances: all },
    "/api/v2/scheduled-maintenances/upcoming.json": { page, scheduled_maintenances: upcoming },
    "/api/v2/scheduled-maintenances/active.json": { page, scheduled_maintenances: active },
  } as Record<string, unknown>
}

const reply = (body: unknown, status = 200, cache = "no-store") =>
  new Response(body === null ? null : JSON.stringify(body), {
    status,
    headers: { ...CORS, "content-type": "application/json; charset=utf-8", "cache-control": cache },
  })

/** GET /api/v2/*: public, no auth, CORS open. Like Statuspage it always answers the last known state and tools judge its age from page.updated_at; 503 only when there is no data at all. */
export async function statuspage(
  request: Request,
  db: D1Database,
  origin: string,
  path: string,
  now: number,
): Promise<Response> {
  if (request.method === "OPTIONS") return reply(null, 204)
  if (request.method !== "GET" && request.method !== "HEAD")
    return new Response(JSON.stringify({ error: "method not allowed" }), {
      status: 405,
      headers: { ...CORS, allow: "GET, HEAD, OPTIONS", "content-type": "application/json; charset=utf-8" },
    })
  try {
    return await answer(db, origin, path, now)
  } catch (e) {
    console.error("status api v2", e instanceof Error ? e.message : e)
    await reportFailure("status-api-v2", e, { rearmMs: 10 * 60_000 }) // no success to observe here: at most one event per 10 minutes
    return reply({ error: "internal error" }, 500) // with the CORS headers, so a browser tool reads the error
  }
}

async function answer(db: D1Database, origin: string, path: string, now: number): Promise<Response> {
  const snap = await readSnapshot(db)
  if (!snap || !snap.at || snap.public.components.every((c) => c.state === "new"))
    return reply({ error: "status data delayed" }, 503)
  const body = bodies(snap, origin, now)[path]
  return body === undefined ? reply({ error: "not found" }, 404) : reply(body, 200, "public, max-age=15")
}
