import catalogData from "../config/components.ts"
import {
  decideComponent,
  decideUnit,
  WINDOW_MS,
  type Evidence,
  type Sample,
  type Series,
  type State,
  type UnitState,
} from "./decide.ts"
import type { Catalog, ComponentSpec, Impact, Incident, Maintenance, Snapshot, UptimeDay } from "./types.ts"
import { loadInventory, withNodes } from "./nodes.ts"
import { uptimePercent } from "./uptime.ts"
import { NO_END_TITLE } from "../src/scripts/model.ts"

/** The fixed part of the catalog (core services and the vantage points). Relay and edge units come from the server's inventory: use loadCatalog. */
export const catalog = catalogData as Catalog
/** The catalog as of now: the fixed components plus a unit per managed node the server lists (lib/nodes.ts). */
export async function loadCatalog(db: D1Database): Promise<Catalog> {
  const { nodes, devices } = await loadInventory(db)
  return withNodes(catalog, nodes, devices)
}
export const unitIds = (cat: Catalog) => new Set(cat.components.flatMap((c) => c.units.map((u) => u.id)))

const DAY = 86_400_000
export const dayOf = (ms: number) => new Date(ms).toISOString().slice(0, 10)
export const minute = (ms: number) => Math.floor(ms / 60_000) * 60_000
export const HISTORY_DAYS = 90
/** How long a gone region's uptime counters are kept. Longer than the longest maintenance window, in which nothing is counted. */
const REGION_KEEP_MS = 14 * DAY
const HOUR = 3_600_000
/** Reports older than this are gone from the page; the rows are deleted by the next hourly prune. */
const REPORT_KEEP_MS = HOUR
const hourOf = (ms: number) => Math.floor(ms / HOUR)
// D1 bills every row a statement scans, and the cron runs every minute: the reads below stay on an index (schema.sql).
export const ALERT_KEEP = 1000,
  ALERT_KEEP_MS = 30 * DAY // the alert log (lib/alerts.ts): newest rows and age
/** How long a unit with no decision yet may show as "new / collecting data" before it is "delayed": a node that no probe ever reports must still show up. */
export const NEW_MS = 30 * 60_000

/** The state of several units as one: all down is major, some down or slow is degraded. New units say nothing; only new units is new. */
const together = (states: UnitState[]): UnitState => {
  const decided = states.filter((s): s is State => s !== "new")
  return decided.length === 0 && states.length > 0 ? "new" : decideComponent(decided)
}

/** A component's regions, each under the id its row, its state and its uptime counters are stored by. */
function regionsOf(c: ComponentSpec) {
  const regions = new Map<string, { id: string; name: string; units: string[] }>()
  for (const u of c.units) {
    if (!u.host) continue
    const id = `${c.id}:region:${u.host.region}`
    const r = regions.get(id) ?? { id, name: u.host.region_name, units: [] }
    r.units.push(u.id)
    regions.set(id, r)
  }
  return [...regions.values()]
}

/** Every unit's state and since when, as one evaluation left it. */
/** What the server says while it is in maintenance. */
export interface Notice {
  text: string
  end?: number
}
/** The id prefix of a window the Worker opened itself. Unlike an announced window it counts as downtime. */
const AUTO = "auto-"
const AUTO_COMPONENTS = ["api", "relays", "edges", "console"] // downloads and the website go on
const AUTO_MS = 3_600_000 // how long such a window is kept without news when the server named no end
const MAX_WINDOW_MS = 7 * 86_400_000

/**
 * The Worker's own maintenance window after this minute's answer: opened while the server says maintenance and no announced
 * window covers the API, closed when its check passes, and left alone when the answer says neither (a silent server). Until a
 * check passes it is the same maintenance: its window is extended however long it lasts, also after it has run out.
 */
function follow(
  db: D1Database,
  now: number,
  seen: Notice | null | undefined,
  own: { id: string; ends: number } | undefined,
  announced: boolean,
): { open: boolean; writes: D1PreparedStatement[]; opened?: Maintenance } {
  const running = own !== undefined && own.ends > now
  if (seen === undefined) return { open: running, writes: [] }
  if (seen === null)
    return {
      open: false,
      writes: own
        ? [
            db.prepare("UPDATE maintenance SET ends = ? WHERE id = ? AND ends > ?").bind(now, own.id, now),
            db.prepare("DELETE FROM kv WHERE k = 'maintenance_window'"),
          ]
        : [],
    }
  const ahead = seen.end !== undefined && seen.end > now
  const title = ahead ? "Paperboat is under maintenance" : NO_END_TITLE
  const ends = ahead ? Math.min(seen.end!, now + MAX_WINDOW_MS) : now + AUTO_MS
  if (own)
    return {
      open: true,
      writes: [
        db
          .prepare("UPDATE maintenance SET title = ?, body = ?, ends = ? WHERE id = ?")
          .bind(title, seen.text, ends, own.id),
      ],
    }
  if (announced) return { open: false, writes: [] }
  const opened = {
    id: AUTO + crypto.randomUUID(),
    title,
    body: seen.text,
    components: AUTO_COMPONENTS,
    starts: now,
    ends,
    created: now,
  }
  return {
    open: true,
    opened,
    writes: [
      db
        .prepare(
          "INSERT INTO maintenance (id, title, body, components, starts, ends, created) VALUES (?, ?, ?, ?, ?, ?, ?)",
        )
        .bind(opened.id, title, seen.text, JSON.stringify(AUTO_COMPONENTS), now, ends, now),
      db
        .prepare("INSERT INTO kv (k, v) VALUES ('maintenance_window', ?) ON CONFLICT(k) DO UPDATE SET v = excluded.v")
        .bind(opened.id),
    ],
  }
}

export type Decided = Map<string, { state: UnitState; since: number }>

export type Reported = Record<string, [number, number, string?]> // unit -> [ok 0/1, ms, error]

/**
 * One row per vantage point and minute. ts is the receipt time unrounded (freshness is judged on it); bucket only dedupes the minute.
 * Two posts of one vantage in the same minute (a node's checks and its canary steps) are merged, the later result of a unit wins.
 */
export async function saveReport(
  db: D1Database,
  vantage: string,
  now: number,
  probeTs: number,
  netOk: boolean,
  build: string,
  results: Reported,
) {
  await db
    .prepare(
      "INSERT INTO reports (vantage, bucket, ts, probe_ts, net_ok, build, results) VALUES (?, ?, ?, ?, ?, ?, ?) ON CONFLICT(vantage, bucket) DO UPDATE SET ts = excluded.ts, probe_ts = excluded.probe_ts, net_ok = excluded.net_ok, build = excluded.build, " +
        "results = CASE WHEN excluded.net_ok = 1 AND reports.net_ok = 1 AND json_valid(reports.results) THEN json_patch(reports.results, excluded.results) ELSE excluded.results END",
    )
    .bind(vantage, minute(now), now, probeTs, netOk ? 1 : 0, build.slice(0, 40), netOk ? JSON.stringify(results) : "{}")
    .run()
}

/**
 * What a probe write must clear: a signed time already stored for this vantage is a replay (an exact copy), and posts are at least
 * RATE_MS apart on the server's clock. Ordering is not judged on the probe's own clock, so a clock that ran ahead and was corrected
 * cannot lock a healthy probe out.
 */
export const RATE_MS = 20_000
export async function admitProbe(
  db: D1Database,
  vantage: string,
  now: number,
  probeTs: number,
): Promise<"ok" | "replayed" | "rate"> {
  const dup = await db
    .prepare("SELECT 1 AS x FROM reports WHERE vantage = ? AND probe_ts = ?")
    .bind(vantage, probeTs)
    .first()
  if (dup) return "replayed"
  // bucket is the minute of ts, so the vantage's newest bucket holds its newest ts.
  const last = await db
    .prepare("SELECT ts FROM reports WHERE vantage = ? ORDER BY bucket DESC LIMIT 1")
    .bind(vantage)
    .first<{ ts: number }>()
  return last && now - last.ts < RATE_MS ? "rate" : "ok"
}

interface Row {
  vantage: string
  ts: number
  results: string
}

/**
 * Re-decide every unit and component from the last minutes of reports and write the changes. Idempotent per minute: the uptime
 * counters advance once for a given minute however often it runs (a cron retry), and the evaluation time is what the page's
 * freshness is judged on. One read batch and one write batch: every call to the database costs the Worker CPU time (README "Limits").
 */
export async function evaluate(
  db: D1Database,
  now: number,
  cat?: Catalog,
  seen?: Notice | null,
): Promise<{
  evidence: Record<string, Evidence[]>
  decided: Decided
  heard: Map<string, number>
  opened?: Maintenance
}> {
  cat ??= await loadCatalog(db)
  const [reports, states, maintained, marks, ownWindow] = await db.batch<Record<string, unknown>>([
    db
      .prepare(
        "SELECT vantage, ts, results FROM reports WHERE vantage IN (SELECT value FROM json_each(?)) AND bucket >= ? AND net_ok = 1 AND ts >= ? ORDER BY ts",
      )
      .bind(JSON.stringify(cat.vantages), minute(now - WINDOW_MS), now - WINDOW_MS),
    db.prepare("SELECT unit, state, since FROM unit_state"),
    db.prepare("SELECT id, components FROM maintenance WHERE starts <= ? AND ends > ?").bind(now, now),
    db.prepare("SELECT v FROM kv WHERE k = 'pruned_hour'"),
    db.prepare("SELECT id, ends FROM maintenance WHERE id = (SELECT v FROM kv WHERE k = 'maintenance_window')"),
  ])
  const rows = reports.results as unknown as Row[],
    prevRows = states.results as { unit: string; state: UnitState; since: number }[]
  const windows = maintained.results as { id: string; components: string }[]
  const announced = new Set(
    windows.filter((w) => !w.id.startsWith(AUTO)).flatMap((w) => JSON.parse(w.components) as string[]),
  )
  const own = follow(
    db,
    now,
    seen,
    ownWindow.results[0] as { id: string; ends: number } | undefined,
    announced.has("api"),
  )
  const prev = new Map(prevRows.map((r) => [r.unit, r.state]))
  const since = new Map(prevRows.map((r) => [r.unit, r.since]))
  const decided: Decided = new Map()
  const parsed = rows.flatMap((r) => {
    try {
      return [{ vantage: r.vantage, ts: r.ts, results: JSON.parse(r.results) as Reported }]
    } catch {
      console.error("status: skipping an unreadable report row")
      return []
    } // one bad row must not stop every decision
  })
  const writes: D1PreparedStatement[] = own.writes
  const evidence: Record<string, Evidence[]> = {}
  const counted: [string, State][] = []
  const setState = (key: string, state: UnitState) =>
    db
      .prepare(
        "INSERT INTO unit_state (unit, state, since) VALUES (?, ?, ?) ON CONFLICT(unit) DO UPDATE SET state = excluded.state, since = excluded.since",
      )
      .bind(key, state, now)
  const live = unitIds(cat) // a node or region that left the inventory, or a device that left PROBE_KEYS, takes its state with it
  for (const comp of cat.components) {
    const states: UnitState[] = []
    for (const unit of comp.units) {
      const series: Series = {
        vantage: unit.vantage,
        samples: parsed.flatMap((r): Sample[] => {
          const hit = r.vantage === unit.vantage ? r.results[unit.feed ?? unit.id] : undefined
          return hit ? [{ ts: r.ts, ok: hit[0] === 1, ms: hit[1] }] : []
        }),
      }
      const old = prev.get(unit.id)
      const d = decideUnit(old === undefined || old === "new" ? "delayed" : old, now, series, unit.slowMs) // a unit never seen before is not green until it has passed (rule 3)
      evidence[unit.id] = d.evidence
      // Until its first real decision (and for at most NEW_MS) a unit with nothing to say yet is "new", not "delayed": it must not turn the whole page "Status data delayed".
      const fresh =
        d.state === "delayed" && (old === undefined || (old === "new" && now - (since.get(unit.id) ?? now) < NEW_MS))
      const unitState: UnitState = fresh ? "new" : d.state
      states.push(unitState)
      const changed = old === undefined || old !== unitState
      if (changed) writes.push(setState(unit.id, unitState))
      decided.set(unit.id, { state: unitState, since: changed ? now : since.get(unit.id)! })
    }
    // Collecting data is neither up nor down, and announced maintenance is not counted; a window the Worker opened itself is downtime.
    const count = (key: string, state: UnitState) => {
      if (!comp.admin && state !== "new" && !announced.has(comp.id))
        counted.push([key, own.open && AUTO_COMPONENTS.includes(comp.id) ? "major" : state])
    }
    const state = together(states)
    if (prev.get(`comp:${comp.id}`) !== state) writes.push(setState(`comp:${comp.id}`, state))
    count(comp.id, state)
    for (const r of comp.admin ? [] : regionsOf(comp)) {
      live.add(r.id)
      const region = together(r.units.map((id) => decided.get(id)!.state))
      if (prev.get(r.id) !== region) writes.push(setState(r.id, region))
      count(r.id, region)
    }
  }
  // The batch is one transaction: the counters and the minute they were counted for move together, so two overlapping runs (or a cron retry) count once between them.
  const thisMinute = minute(now)
  writes.push(
    db
      .prepare(
        "INSERT INTO uptime_day (component, day, up, degraded, down, delayed) SELECT json_extract(value, '$[0]'), ?2, json_extract(value, '$[1]') = 'operational', json_extract(value, '$[1]') = 'degraded', json_extract(value, '$[1]') = 'major', json_extract(value, '$[1]') = 'delayed' " +
          "FROM json_each(?1) WHERE coalesce((SELECT CAST(v AS INTEGER) FROM kv WHERE k = 'uptime_minute'), 0) < ?3 ON CONFLICT(component, day) DO UPDATE SET up = up + excluded.up, degraded = degraded + excluded.degraded, down = down + excluded.down, delayed = delayed + excluded.delayed",
      )
      .bind(JSON.stringify(counted), dayOf(now), thisMinute),
    db
      .prepare(
        "INSERT INTO kv (k, v) VALUES ('uptime_minute', ?) ON CONFLICT(k) DO UPDATE SET v = excluded.v WHERE CAST(kv.v AS INTEGER) < CAST(excluded.v AS INTEGER)",
      )
      .bind(String(thisMinute)),
  )
  for (const unit of prev.keys())
    if (!unit.startsWith("comp:") && !live.has(unit))
      writes.push(db.prepare("DELETE FROM unit_state WHERE unit = ?").bind(unit))
  const put = (k: string, v: string) =>
    db.prepare("INSERT INTO kv (k, v) VALUES (?, ?) ON CONFLICT(k) DO UPDATE SET v = excluded.v").bind(k, v)
  writes.push(put("evidence", JSON.stringify(evidence)), put("evaluated_at", String(now)))
  // The prunes scan their tables even when nothing is due, so they run once an hour (the marker commits with them).
  const hour = String(hourOf(now))
  if ((marks.results as { v: string }[])[0]?.v !== hour) {
    writes.push(db.prepare("DELETE FROM reports WHERE ts < ?").bind(now - REPORT_KEEP_MS))
    writes.push(
      db
        .prepare(
          "DELETE FROM alerts WHERE received < ? OR seq < (SELECT seq FROM alerts ORDER BY seq DESC LIMIT 1 OFFSET ?)",
        )
        .bind(now - ALERT_KEEP_MS, ALERT_KEEP - 1),
    ) // the alert log stays bounded
    writes.push(db.prepare("DELETE FROM uptime_day WHERE day < ?").bind(dayOf(now - (HISTORY_DAYS + 10) * DAY)))
    writes.push(
      db
        .prepare(
          "DELETE FROM kv WHERE (k LIKE 'sub:%' AND k < ?) OR (k LIKE 'idem:%' AND CAST(json_extract(v, '$.ts') AS INTEGER) < ?)",
        )
        .bind(`sub:${dayOf(now - 7 * DAY)}`, now - 86_400_000),
    )
    // A region gone from the inventory leaves the page at once; its history goes later, so a node drained for a while keeps it.
    writes.push(
      db
        .prepare(
          "DELETE FROM uptime_day WHERE component IN (SELECT component FROM uptime_day WHERE component LIKE '%:region:%' GROUP BY component HAVING max(day) < ?)",
        )
        .bind(dayOf(now - REGION_KEEP_MS)),
    )
    writes.push(put("pruned_hour", hour))
  }
  await db.batch(writes)
  return { evidence, decided, heard: new Map(rows.map((r) => [r.vantage, r.ts])), opened: own.opened } // oldest first: the newest wins
}

type DayRow = UptimeDay & { component: string }

/**
 * The uptime counters of the last HISTORY_DAYS, oldest day first. evaluate counts into the current day only, so the past days
 * are read from the table once an hour and kept in one kv row (a hand edit of a past day shows within the hour).
 */
async function pastDays(db: D1Database, now: number, cached: string | undefined): Promise<DayRow[]> {
  const hour = hourOf(now)
  try {
    const past = cached ? (JSON.parse(cached) as { hour: number; rows: DayRow[] }) : null
    if (past?.hour === hour) return past.rows
  } catch {
    /* an unreadable copy is read again from the table */
  }
  const rows = (
    await db
      .prepare(`${DAY_ROWS} WHERE day >= ? AND day < ? ORDER BY day`)
      .bind(dayOf(now - HISTORY_DAYS * DAY), dayOf(now))
      .all<DayRow>()
  ).results
  await db
    .prepare("INSERT INTO kv (k, v) VALUES ('uptime_past', ?) ON CONFLICT(k) DO UPDATE SET v = excluded.v")
    .bind(JSON.stringify({ hour, rows }))
    .run()
  return rows
}
const DAY_ROWS = "SELECT component, day, up, degraded, down, delayed FROM uptime_day"

/**
 * The snapshot the page reads. `at` is the last time units were decided, never the time of this rebuild: an admin write
 * (incident, maintenance) refreshes the incident text but cannot make old decisions look fresh.
 */
export async function buildSnapshot(db: D1Database, now: number, built = Date.now(), cat?: Catalog): Promise<Snapshot> {
  const since = now - HISTORY_DAYS * DAY
  cat ??= await loadCatalog(db)
  type Rows<T> = { results: T[] }
  const [states, today, incidents, updates, maint, kv, heart, subs] = (await db.batch([
    db.prepare("SELECT unit, state, since FROM unit_state"),
    db.prepare(`${DAY_ROWS} WHERE day >= ? ORDER BY day`).bind(dayOf(now)),
    db
      .prepare("SELECT * FROM incidents WHERE resolved IS NULL OR resolved >= ? ORDER BY created DESC LIMIT 200")
      .bind(since),
    db.prepare("SELECT incident_id, status, body, ts FROM incident_updates WHERE ts >= ? ORDER BY ts DESC").bind(since),
    db.prepare("SELECT * FROM maintenance WHERE ends >= ? ORDER BY starts").bind(now - 7 * DAY),
    db.prepare("SELECT k, v FROM kv WHERE k IN ('uptime_past', 'evidence', 'evaluated_at')"),
    // Each vantage's newest report (its newest bucket), not a GROUP BY over every row.
    db
      .prepare(
        "SELECT r.vantage, r.ts AS last, r.build, r.net_ok FROM json_each(?) AS v JOIN reports AS r ON r.vantage = v.value AND r.bucket = (SELECT MAX(bucket) FROM reports WHERE vantage = v.value) WHERE r.ts >= ?",
      )
      .bind(JSON.stringify(cat.vantages), now - REPORT_KEEP_MS),
    db.prepare("SELECT COUNT(*) AS n FROM subscribers WHERE confirmed = 1"),
  ])) as unknown as [
    Rows<{ unit: string; state: UnitState; since: number }>,
    Rows<DayRow>,
    Rows<{
      id: string
      title: string
      status: string
      components: string
      created: number
      updated: number
      resolved: number | null
      impact: Impact
    }>,
    Rows<{ incident_id: string; status: string; body: string; ts: number }>,
    Rows<{
      id: string
      title: string
      body: string
      components: string
      starts: number
      ends: number
      created: number
    }>,
    Rows<{ k: string; v: string }>,
    Rows<{ vantage: string; last: number; build: string; net_ok: number }>,
    Rows<{ n: number }>,
  ]
  const stored = new Map(kv.results.map((r) => [r.k, r.v]))
  const days = [...(await pastDays(db, now, stored.get("uptime_past"))), ...today.results]
  const state = new Map(states.results.map((r) => [r.unit, r]))
  const maintenance: Maintenance[] = maint.results.map((m) => ({ ...m, components: JSON.parse(m.components) }))
  const active = (id: string) => maintenance.some((m) => m.starts <= now && m.ends > now && m.components.includes(id))
  const stateOf = (id: string) => state.get(id)?.state ?? ("delayed" as UnitState)
  const hosts: Snapshot["admin"]["hosts"] = [],
    checks: Snapshot["admin"]["checks"] = []
  for (const c of cat.components)
    if (c.admin)
      checks.push(
        ...c.units.map((u) => ({
          component: c.id,
          id: u.id,
          name: u.name ?? u.id,
          state: stateOf(u.id),
          device: u.device ?? "",
        })),
      ) // the probe device's units: the admin view only
  const history = (key: string) => {
    const mine = days
      .filter((d) => d.component === key)
      .map(({ day, up, degraded, down, delayed }) => ({ day, up, degraded, down, delayed }))
    return { days: mine, uptime: uptimePercent(mine) }
  }
  const components = cat.components
    .filter((c) => !c.admin)
    .map((c) => {
      const comp = state.get(`comp:${c.id}`)
      for (const u of c.units)
        if (u.host) hosts.push({ component: c.id, id: u.id, name: u.name ?? u.id, state: stateOf(u.id) })
      const regions = regionsOf(c).map((r) => {
        const region = together(r.units.map(stateOf))
        const shown = active(c.id) ? ("maintenance" as const) : region
        const impact = shown === "major" || shown === "degraded" ? c.impact?.[shown] : undefined
        return {
          id: r.id,
          name: r.name,
          state: shown,
          since: state.get(r.id)?.since ?? now,
          ...(impact ? { impact: impact.replaceAll("{region}", r.name) } : {}),
          ...history(r.id),
        }
      }) // one row per region, not per host
      return {
        id: c.id,
        name: c.name,
        note: c.note,
        state: active(c.id) ? ("maintenance" as const) : (comp?.state ?? "delayed"),
        since: comp?.since ?? now,
        units: [
          ...c.units.filter((u) => !u.host).map((u) => ({ id: u.id, name: u.name ?? u.id, state: stateOf(u.id) })),
          ...regions,
        ],
        ...history(c.id),
      }
    })
  const byIncident = new Map<string, Incident["updates"]>()
  for (const u of updates.results)
    byIncident.set(u.incident_id, [
      ...(byIncident.get(u.incident_id) ?? []),
      { status: u.status, body: u.body, ts: u.ts },
    ])
  const snapshot: Snapshot = {
    at: Number(stored.get("evaluated_at") ?? 0),
    public: {
      components,
      incidents: incidents.results.map((i) => ({
        ...i,
        components: JSON.parse(i.components),
        updates: byIncident.get(i.id) ?? [],
      })),
      maintenance,
    },
    admin: {
      evidence: JSON.parse(stored.get("evidence") ?? "{}"),
      vantages: cat.vantages.map((v) => {
        const h = heart.results.find((r) => r.vantage === v)
        return { vantage: v, last: h?.last ?? null, net_ok: h ? h.net_ok === 1 : null, build: h?.build ?? "" }
      }),
      hosts,
      checks,
      subscribers: subs.results[0]?.n ?? 0,
    },
  }
  // A build that started earlier never overwrites one that started later: it may have read before a newer write committed.
  await db
    .prepare(
      "INSERT INTO snapshot (id, at, built, body) VALUES (1, ?, ?, ?) ON CONFLICT(id) DO UPDATE SET at = excluded.at, built = excluded.built, body = excluded.body WHERE excluded.built >= snapshot.built",
    )
    .bind(snapshot.at, built, JSON.stringify(snapshot))
    .run()
  return snapshot
}

export async function readSnapshot(db: D1Database): Promise<Snapshot | null> {
  const row = await db.prepare("SELECT body FROM snapshot WHERE id = 1").first<{ body: string }>()
  return row ? (JSON.parse(row.body) as Snapshot) : null
}
