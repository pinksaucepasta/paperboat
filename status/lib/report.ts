import type { Env } from "./types.ts"

/**
 * Failures of the Worker itself, reported to GlitchTip (the Sentry-protocol store endpoint of the DSN in the SENTRY_DSN
 * secret; without it nothing is sent). The SDKs are not used: a Worker needs one POST, and an event here is built from a
 * fixed list of fields so no cause text, request, header, body or user content can be in it: the site (a fixed name of the
 * code path), the error's type, and its stack frames (function and file:line of the bundle; deploy.sh uploads the bundle's
 * source maps under RELEASE, so GlitchTip shows the original file:line).
 *
 * One event per site per streak: the first failure is sent, the rest of the streak is not until `failureOver(site)` (the
 * site worked again). The streak lives in D1 (`kv`), because every cron minute and request may run in a new isolate. A
 * site with no success to observe (the API's catch-all) passes `rearmMs`, so a long outage still sends at most one event
 * per that interval. Reporting never throws and never waits more than a few seconds.
 */
type Target = { db: D1Database; dsn?: string; release?: string }
let target: Target | undefined
const memory = new Map<string, { failing: boolean; at: number }>() // site -> what this isolate last saw, and when
const memoryTrustMs = 60_000 // another isolate may have started or ended the streak since: the database decides after this
const sendTimeoutMs = 3000

/** Called at each entry point (cron tick, API request) so the reporter knows the database and the DSN. */
export function armReporting(env: Pick<Env, "DB" | "SENTRY_DSN" | "RELEASE">): void {
  target = { db: env.DB, dsn: env.SENTRY_DSN, release: env.RELEASE }
}

/** What the database says is failing right now (one read for the whole run): a site that is not in it needs no write to be cleared. */
export function knownFailures(failing: Set<string>, sites: string[]): void {
  const at = Date.now()
  for (const site of sites) if (!failing.has(site)) memory.set(site, { failing: false, at })
}

/** The store URL and key of a DSN (`https://<key>@<host>/<project>`), or null when it is not one. */
export function parseDsn(dsn: string | undefined): { url: string; key: string } | null {
  if (!dsn || !URL.canParse(dsn)) return null
  const u = new URL(dsn)
  const project = u.pathname.split("/").filter(Boolean).pop()
  if (u.protocol !== "https:" || !u.username || !project || !/^\d{1,20}$/.test(project)) return null
  const prefix = u.pathname.slice(0, u.pathname.lastIndexOf("/"))
  return { url: `${u.origin}${prefix}/api/${project}/store/`, key: u.username }
}

type Frame = { function?: string; filename: string; abs_path: string; lineno: number; colno: number; in_app: boolean }
/** `at fn (file:1:2)` / `at file:1:2` lines of a V8 stack, oldest call first, with only the file's last path part. */
export function framesOf(stack: string | undefined): Frame[] {
  const frames: Frame[] = []
  for (const line of (stack ?? "").split("\n")) {
    const m = /^\s*at (?:(.*?) \()?(.*?):(\d+):(\d+)\)?\s*$/.exec(line)
    if (!m) continue
    const filename =
      m[2]
        .replace(/[?#].*$/, "")
        .split(/[/\\]/)
        .pop() || "worker.js"
    frames.push({
      function: m[1]?.replace(/^async /, "") || undefined,
      filename,
      abs_path: `app:///${filename}`,
      lineno: Number(m[3]),
      colno: Number(m[4]),
      in_app: true,
    })
  }
  return frames.reverse().slice(-50)
}

/** True when this failure starts a streak: its row is new, or (with `rearmMs`) older than that. */
async function startsStreak(db: D1Database, site: string, rearmMs: number | undefined, now: number): Promise<boolean> {
  const res = await db
    .prepare(
      "INSERT INTO kv (k, v) VALUES (?, ?) ON CONFLICT(k) DO UPDATE SET v = excluded.v WHERE CAST(kv.v AS INTEGER) <= ?",
    )
    .bind(`failing:${site}`, String(now), rearmMs === undefined ? -1 : now - rearmMs)
    .run()
  return res.meta.changes === 1
}

export async function reportFailure(site: string, error: unknown, opts: { rearmMs?: number } = {}): Promise<void> {
  const t = target
  const dsn = parseDsn(t?.dsn)
  if (!t || !dsn) return
  try {
    const now = Date.now()
    const seen = memory.get(site)
    if (seen?.failing && now - seen.at < (opts.rearmMs ?? memoryTrustMs)) return
    let first = true
    try {
      first = await startsStreak(t.db, site, opts.rearmMs, now)
    } catch {
      first = !seen?.failing
    } // D1 itself may be the outage: once per isolate then
    memory.set(site, { failing: true, at: now })
    if (!first) return
    const type = error instanceof Error && /^[A-Za-z][A-Za-z0-9_]{0,60}$/.test(error.name) ? error.name : "Error"
    const event = {
      event_id: crypto.randomUUID().replaceAll("-", ""),
      timestamp: now / 1000,
      platform: "javascript",
      level: "error",
      release: t.release,
      tags: { site, component: "status" },
      exception: {
        values: [
          {
            type,
            value: `${site} failed`,
            stacktrace: { frames: framesOf(error instanceof Error ? error.stack : new Error().stack) },
          },
        ],
      },
    }
    await fetch(dsn.url, {
      method: "POST",
      headers: {
        "content-type": "application/json",
        "x-sentry-auth": `Sentry sentry_version=7, sentry_client=paperboat-status/1, sentry_key=${dsn.key}`,
      },
      body: JSON.stringify(event),
      signal: AbortSignal.timeout(sendTimeoutMs),
    })
  } catch (e) {
    console.error("status report", e instanceof Error ? e.name : "failed") // the reporter cannot report itself
  }
}

/** `site` worked: its next failure starts a new streak. */
export async function failureOver(site: string): Promise<void> {
  const seen = memory.get(site)
  if (!target || (seen && !seen.failing && Date.now() - seen.at < memoryTrustMs)) return
  try {
    await target.db.prepare("DELETE FROM kv WHERE k = ?").bind(`failing:${site}`).run()
  } catch {
    return
  }
  memory.set(site, { failing: false, at: Date.now() })
}
