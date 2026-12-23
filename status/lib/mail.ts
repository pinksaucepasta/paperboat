import { LogLevel, WorkerMailer } from "worker-mailer"
import type { Problem } from "./problems.ts"
import type { Env, Incident } from "./types.ts"

export const esc = (s: string) => s.replace(/[&<>"']/g, (c) => ({ "&": "&amp;", "<": "&lt;", ">": "&gt;", '"': "&quot;", "'": "&#39;" })[c]!)
const origin = (env: Env) => (env.PUBLIC_ORIGIN ?? "").replace(/\/$/, "")
const server = (env: Env) => env.MAIL_HOST && env.MAIL_USER && env.MAIL_KEY && env.MAIL_FROM
export const mailEnabled = (env: Env) => Boolean(server(env) && env.PUBLIC_ORIGIN)

interface Mail { to: string; subject: string; html: string; /** the same for a repeated mail: it becomes the Message-ID */ key: string }

const CONNECTIONS = 4 // a Worker may hold six at once, and mail services take about ten mails a second

/** Hands the mails to the mail server and returns the errors, one per mail it did not take. Always port 465 (TLS from the first byte): on 587
 * the library would send the password in plain text to a server that does not offer STARTTLS. */
async function deliver(env: Env, mails: Mail[]): Promise<Error[]> {
  const [, name, email] = /^(.*?)\s*<([^<>\s]+)>$/.exec(env.MAIL_FROM!) ?? [null, "", env.MAIL_FROM!]
  const lanes = Array.from({ length: Math.min(CONNECTIONS, mails.length) }, (_, lane) => mails.filter((_, i) => i % CONNECTIONS === lane))
  const results = await Promise.all(lanes.map(async (lane) => {
    const mailer = await WorkerMailer.connect({ host: env.MAIL_HOST!, port: 465, secure: true, credentials: { username: env.MAIL_USER!, password: env.MAIL_KEY! }, authType: "plain", logLevel: LogLevel.NONE, socketTimeoutMs: 10_000 })
      .catch((e: Error) => e)
    if (mailer instanceof Error) return lane.map(() => mailer)
    // All at once: the library sends them in order, and fails those still waiting when the connection ends.
    const done = await Promise.allSettled(lane.map((m) => mailer.send({
      from: { name, email }, to: m.to, subject: m.subject.replace(/[\r\n]+/g, " "), html: m.html, headers: { "Message-ID": `<${m.key}@${email.split("@").pop()}>` },
    })))
    await mailer.close().catch(() => {})
    return done.flatMap((d) => (d.status === "rejected" ? [d.reason as Error] : []))
  }))
  // The library's error text holds the address: only the server's code goes on, to logs and to the error tracker.
  return results.flat().map((e) => new Error(`mail server ${/[\s>]([45]\d\d)[ -]/.exec(e.message)?.[1]?.replace(/^/, "answered ") ?? "did not answer"}`))
}

async function send(env: Env, to: string, subject: string, html: string, key: string) {
  const [failed] = await deliver(env, [{ to, subject, html, key }])
  if (failed) throw failed
}

export const sendConfirmation = (env: Env, email: string, token: string) =>
  send(env, email, "Confirm your Paperboat status updates",
    `<p>Confirm to get an email when Paperboat has an incident or planned maintenance.</p><p><a href="${origin(env)}/api/confirm?t=${token}">Confirm</a></p>`,
    `confirm-${token}-${Math.floor(Date.now() / 600_000)}`)

/** One mail per confirmed subscriber for an incident update; failures are counted, never thrown at the admin. */
export async function sendIncident(env: Env, subs: { email: string; token: string }[], incident: Incident, update: { status: string; body: string }, key: string) {
  const failed = await deliver(env, subs.map((s) => ({
    to: s.email,
    subject: `[${update.status}] ${incident.title}`,
    html: `<h2>${esc(incident.title)}</h2><p><b>${esc(update.status)}</b></p><p>${esc(update.body).replace(/\n/g, "<br>")}</p>` +
      `<p><a href="${origin(env)}">${origin(env)}</a> · <a href="${origin(env)}/api/unsubscribe?t=${s.token}">Unsubscribe</a></p>`,
    key: `${key}-${s.token}`,
  })))
  return failed.length
}

export const alertMailEnabled = (env: Env) => Boolean(server(env) && env.ALERT_MAIL_TO)

const age = (ms: number) => { const m = Math.max(1, Math.round(ms / 60_000)); return m < 60 ? `${m} min` : m < 2880 ? `${Math.round(m / 60)} h` : `${Math.round(m / 1440)} days` }
/** One mail for everything that is due (lib/problems.ts): what is wrong now, or the morning list. */
export function sendProblems(env: Env, list: Problem[], kind: "now" | "morning", now: number) {
  const subject = kind === "now" ? `Paperboat: ${list[0].title}${list.length > 1 ? ` (and ${list.length - 1} more)` : ""}` : `Paperboat this morning: ${list.length} open`
  const page = env.ACCESS_TEAM && env.ACCESS_AUD ? `<p><a href="${origin(env)}/problems">All problems</a></p>` : ""
  const html = list.map((p) => `<p><b>${esc(p.title)}</b><br>${esc(p.detail)} For ${age(now - p.since)}.${p.link ? ` <a href="${esc(p.link)}">Open</a>` : ""}</p>`).join("") + page
  return send(env, env.ALERT_MAIL_TO!, subject.slice(0, 200), html, `problems-${kind}-${list.map((p) => p.seq).join("-")}`.slice(0, 200))
}
