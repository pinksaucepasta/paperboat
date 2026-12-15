import { alertMailEnabled, sendAlertMail, type AlertLine } from "./mail.ts"
import { verifySigned } from "./probe.ts"
import type { Change } from "./store.ts"
import type { Env } from "./types.ts"

export const ALERT_MAX_BODY = 8192
export const ALERT_MAX_LINES = 20
export const ALERT_RATE_PER_HOUR = 120 // new lines one vantage may add an hour: what a runaway canary can make us store and mail
const ID = /^[A-Za-z0-9_-]{8,64}$/, STEP = /^[\w.:>-]{1,64}$/

export interface Answer { status: number; body: unknown; retryAfter?: number }

function wellFormed(l: unknown): l is AlertLine {
  const x = l as Record<string, unknown> | null
  return !!x && typeof x.id === "string" && ID.test(x.id) && (x.kind === "red" || x.kind === "recovered") && typeof x.step === "string" && STEP.test(x.step) &&
    typeof x.text === "string" && x.text.length > 0 && x.text.length <= 300 && !/[\r\n]/.test(x.text) && typeof x.at === "string" && x.at.length <= 40 && !Number.isNaN(Date.parse(x.at))
}

/** Store the lines once by (vantage, id) and send one mail for the ones this call added; a failed mail leaves them stored (the pull endpoint has them). */
async function record(env: Env, vantage: string, lines: AlertLine[], now: number): Promise<"sent" | "failed" | "off"> {
  const db = env.DB
  const inserted = await db.batch(lines.map((l) => db.prepare("INSERT OR IGNORE INTO alerts (vantage, id, kind, step, text, at, received) VALUES (?, ?, ?, ?, ?, ?, ?)").bind(vantage, l.id, l.kind, l.step, l.text, l.at, now)))
  const fresh = lines.filter((_, i) => inserted[i].meta.changes === 1) // a concurrent post of the same id inserted it first: that post mails it
  if (fresh.length === 0 || !alertMailEnabled(env)) return "off"
  try {
    await sendAlertMail(env, vantage, fresh)
    await db.batch(fresh.map((l) => db.prepare("UPDATE alerts SET mailed = 1 WHERE vantage = ? AND id = ?").bind(vantage, l.id)))
    return "sent"
  } catch (e) { console.error("status alert mail", e instanceof Error ? e.message : e); return "failed" }
}

/** POST /api/probe/alert: signed like a probe report (same vantage key). Every valid line is stored once by (vantage, id) and one mail covers the new ones. */
export async function postAlerts(env: Env, request: Request, body: string, now: number): Promise<Answer> {
  if (body.length > ALERT_MAX_BODY) return { status: 413, body: { error: "too large" } }
  const signed = await verifySigned(env, request, body, now)
  if (typeof signed === "string") return { status: 401, body: { error: signed } }
  const { vantage, data } = signed
  const lines = data.lines
  if (!Array.isArray(lines) || lines.length === 0 || lines.length > ALERT_MAX_LINES) return { status: 400, body: { error: `1 to ${ALERT_MAX_LINES} lines` } }
  const db = env.DB
  const rejected: (string | null)[] = [], valid: AlertLine[] = []
  for (const l of lines) {
    if (wellFormed(l)) valid.push(l)
    else rejected.push(typeof (l as { id?: unknown } | null)?.id === "string" ? (l as { id: string }).id.slice(0, 64) : null)
  }
  const accepted = [...new Set(valid.map((l) => l.id))]
  const known = new Set<string>()
  if (accepted.length > 0) {
    const marks = accepted.map(() => "?").join(",")
    for (const r of (await db.prepare(`SELECT id FROM alerts WHERE vantage = ? AND id IN (${marks})`).bind(vantage, ...accepted).all<{ id: string }>()).results) known.add(r.id)
  }
  const added = valid.filter((l, i) => !known.has(l.id) && valid.findIndex((m) => m.id === l.id) === i)
  // Known and rejected lines are always answered: a node must be able to drain its spool whatever the rate says.
  if (added.length === 0) return { status: 200, body: { accepted, rejected, mail: "off" } }
  const recent = (await db.prepare("SELECT COUNT(*) AS n FROM alerts WHERE vantage = ? AND received > ?").bind(vantage, now - 3_600_000).first<{ n: number }>())?.n ?? 0
  if (recent + added.length > ALERT_RATE_PER_HOUR) return { status: 429, body: { error: "too many alerts" }, retryAfter: 60 }
  const mail = await record(env, vantage, added, now)
  return { status: 200, body: { accepted, rejected, mail } }
}

/** GET /api/alerts?after=<seq>&limit=<n>: the bounded log, for a reader that holds ALERTS_TOKEN (checked by the caller). */
export async function listAlerts(env: Env, url: URL): Promise<Answer> {
  const num = (v: string | null, fallback: number) => { const n = Math.floor(Number(v ?? fallback)); return Number.isSafeInteger(n) ? n : fallback }
  const after = Math.max(0, num(url.searchParams.get("after"), 0))
  const limit = Math.min(100, Math.max(1, num(url.searchParams.get("limit"), 100)))
  const rows = (await env.DB.prepare("SELECT seq, vantage, id, kind, step, text, at, received, mailed FROM alerts WHERE seq > ? ORDER BY seq LIMIT ?").bind(after, limit).all<{ seq: number }>()).results
  return { status: 200, body: { alerts: rows, next: rows.length ? rows[rows.length - 1].seq : after } }
}

/** The vantage the Worker's own state-change alerts are stored under. */
export const STATUS_ALERTS = "status"

/**
 * Mail the operator when a unit the Worker decided turns red (major) and when it is green again: public units from the Worker's own
 * checks and the admin units from the probe device alike. A unit that flaps between red and degraded is mailed once, until it is green (a red unit that went silent and came back counts as green again).
 * It runs in the cron, so it needs no chat session and no probe host.
 */
export async function alertChanges(env: Env, changes: Change[], now: number): Promise<void> {
  const worth = changes.filter((c) => c.to === "major" || (c.to === "operational" && (c.from === "degraded" || c.from === "major" || c.from === "delayed")))
  if (worth.length === 0) return
  const last = new Map((await env.DB.prepare("SELECT step, kind FROM alerts WHERE vantage = ? AND seq IN (SELECT MAX(seq) FROM alerts WHERE vantage = ? GROUP BY step)")
    .bind(STATUS_ALERTS, STATUS_ALERTS).all<{ step: string; kind: string }>()).results.map((r) => [r.step, r.kind]))
  const at = new Date(now).toISOString()
  const lines = worth.flatMap((c): AlertLine[] => {
    const step = c.unit, kind = c.to === "major" ? "red" : "recovered"
    if ((last.get(step) === "red") === (kind === "red")) return [] // red while already red, or back while never red
    const id = `${kind}-${Math.floor(now / 60_000)}-${c.unit.replace(/[^\w-]/g, "_")}`
    return [{ id, kind, step, text: `${c.name} is ${kind === "red" ? "down" : "back"}`.slice(0, 300).replace(/[\r\n]/g, " "), at }]
  })
  for (let i = 0; i < lines.length; i += ALERT_MAX_LINES) await record(env, STATUS_ALERTS, lines.slice(i, i + ALERT_MAX_LINES), now) // one mail per 20 lines, none dropped
}
