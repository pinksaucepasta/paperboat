import type { Env, Incident } from "./types.ts"

export const esc = (s: string) => s.replace(/[&<>"']/g, (c) => ({ "&": "&amp;", "<": "&lt;", ">": "&gt;", '"': "&quot;", "'": "&#39;" })[c]!)
const origin = (env: Env) => (env.PUBLIC_ORIGIN ?? "").replace(/\/$/, "")
export const mailEnabled = (env: Env) => Boolean(env.MAIL_ENDPOINT && env.MAIL_KEY && env.MAIL_FROM && env.PUBLIC_ORIGIN)

async function send(env: Env, to: string, subject: string, html: string, key: string) {
  const res = await fetch(env.MAIL_ENDPOINT!, {
    method: "POST",
    headers: { authorization: `Bearer ${env.MAIL_KEY}`, "content-type": "application/json", "idempotency-key": key },
    body: JSON.stringify({ from: env.MAIL_FROM, to: [to], subject, html }),
    signal: AbortSignal.timeout(10_000),
  })
  if (!res.ok) throw new Error(`mail provider answered ${res.status}`)
}

export const sendConfirmation = (env: Env, email: string, token: string) =>
  send(env, email, "Confirm your Paperboat status updates",
    `<p>Confirm to get an email when Paperboat has an incident or planned maintenance.</p><p><a href="${origin(env)}/api/confirm?t=${token}">Confirm</a></p>`,
    `confirm-${token}-${Math.floor(Date.now() / 600_000)}`)

/** One mail per confirmed subscriber for an incident update; failures are counted, never thrown at the admin. */
export async function sendIncident(env: Env, subs: { email: string; token: string }[], incident: Incident, update: { status: string; body: string }, key: string) {
  let failed = 0
  for (let i = 0; i < subs.length; i += 10) {
    const done = await Promise.allSettled(subs.slice(i, i + 10).map((s) =>
      send(env, s.email, `[${update.status}] ${incident.title}`,
        `<h2>${esc(incident.title)}</h2><p><b>${esc(update.status)}</b></p><p>${esc(update.body).replace(/\n/g, "<br>")}</p>` +
        `<p><a href="${origin(env)}">${origin(env)}</a> · <a href="${origin(env)}/api/unsubscribe?t=${s.token}">Unsubscribe</a></p>`,
        `${key}-${s.token}`)))
    failed += done.filter((d) => d.status === "rejected").length
  }
  return failed
}

export const alertMailEnabled = (env: Env) => Boolean(env.MAIL_ENDPOINT && env.MAIL_KEY && env.MAIL_FROM && env.ALERT_MAIL_TO)

export interface AlertLine { id: string; kind: "red" | "recovered"; step: string; text: string; at: string }
/** One mail per post of canary alert lines to the owner address from config. A line whose mail failed stays stored with mailed = 0 and is not mailed again (the pull log has it). */
export function sendAlertMail(env: Env, vantage: string, lines: AlertLine[]) {
  const head = lines[0], more = lines.length > 1 ? ` (+${lines.length - 1} more)` : ""
  const subject = `[Paperboat canary] ${head.kind === "red" ? "RED" : "RECOVERED"} ${head.step} (${vantage})${more}`.replace(/[\r\n]/g, " ")
  const html = lines.map((l) => `<p><b>${l.kind === "red" ? "RED" : "RECOVERED"}</b> ${esc(l.step)} · ${esc(l.at)}<br>${esc(l.text)}</p>`).join("") + `<p>From ${esc(vantage)}.</p>`
  return send(env, env.ALERT_MAIL_TO!, subject, html, `alert-${vantage}-${lines.map((l) => l.id).join("-")}`.slice(0, 200))
}
