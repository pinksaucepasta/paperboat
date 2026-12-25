import { LogLevel, WorkerMailer } from "worker-mailer"
import type { Problem } from "./problems.ts"
import type { Env } from "./types.ts"

export const esc = (s: string) =>
  s.replace(/[&<>"']/g, (c) => ({ "&": "&amp;", "<": "&lt;", ">": "&gt;", '"': "&quot;", "'": "&#39;" })[c]!)
const origin = (env: Env) => (env.PUBLIC_ORIGIN ?? "").replace(/\/$/, "")
const server = (env: Env) => env.MAIL_HOST && env.MAIL_USER && env.MAIL_KEY && env.MAIL_FROM
export const mailEnabled = (env: Env) => Boolean(server(env) && env.PUBLIC_ORIGIN)

interface Mail {
  to: string
  subject: string
  html: string
  /** the same for a repeated mail: it becomes the Message-ID */ key: string
}

/** `untold`: the mail server failed before it heard of this mail (no connection, sign-in or sender refused), so every mail fails like it.
 * `refused`: the address does not exist. */
class MailError extends Error {
  untold: boolean
  refused: boolean
  constructor(cause: Error, untold: boolean) {
    // The library's error text holds the address: only the server's code goes on, to logs and to the error tracker.
    const code = /[\s>]([45]\d\d)[ -]/.exec(cause.message)?.[1]
    super(`mail server ${code ? `answered ${code}` : "did not answer"}`)
    this.untold = untold || cause.message.startsWith("Invalid MAIL FROM")
    // Only a reply about the address itself (RFC 3463): servers also refuse the sender at this step, as "554 5.7.1 relay access denied".
    this.refused = /^Invalid RCPT TO: .* 5\d\d[ -]5\.(1\.(1|2|3|6|10)|2\.1)\b/.test(cause.message)
  }
}

const CONNECTIONS = 4 // a Worker may hold six at once, and mail services take about ten mails a second
const SUBJECT_BYTES = 300 // the library writes an encoded subject as one line, up to three characters a byte, and a line may hold 998

const hash = async (text: string) =>
  [...new Uint8Array(await crypto.subtle.digest("SHA-256", new TextEncoder().encode(text)))]
    .map((b) => b.toString(16).padStart(2, "0"))
    .join("")

/** Hands the mails to the mail server and calls `done` for each as soon as it is taken or not. Always port 465 (TLS from the first byte):
 * on 587 the library would send the password in plain text to a server that does not offer STARTTLS. */
async function deliver<M extends Mail>(
  env: Env,
  mails: M[],
  done: (mail: M, error?: MailError) => Promise<unknown>,
): Promise<void> {
  const [, name, email] = /^(.*?)\s*<([^<>\s]+)>$/.exec(env.MAIL_FROM!) ?? [null, "", env.MAIL_FROM!]
  const lanes = Array.from({ length: Math.min(CONNECTIONS, mails.length) }, (_, lane) =>
    mails.filter((_, i) => i % CONNECTIONS === lane),
  )
  let unnoted: unknown
  const note = (m: M, error?: MailError) =>
    done(m, error)
      .catch(() => done(m, error))
      .catch((e: unknown) => {
        unnoted = e
      }) // the other mails go on: each must be noted
  await Promise.all(
    lanes.map(async (lane) => {
      const mailer = await WorkerMailer.connect({
        host: env.MAIL_HOST!,
        port: 465,
        secure: true,
        credentials: { username: env.MAIL_USER!, password: env.MAIL_KEY! },
        authType: "plain",
        logLevel: LogLevel.NONE,
        socketTimeoutMs: 10_000,
        responseTimeoutMs: 10_000,
      }).catch((e: Error) => e)
      if (mailer instanceof Error) {
        await Promise.all(lane.map((m) => note(m, new MailError(mailer, true))))
        return
      }
      // All at once: the library sends them in order, and fails those still waiting when the connection ends.
      await Promise.all(
        lane.map(async (m) => {
          const subject = new TextDecoder()
            .decode(new TextEncoder().encode(m.subject.replace(/[\r\n]+/g, " ")).slice(0, SUBJECT_BYTES))
            .replace(/\uFFFD$/, "")
          const headers: Record<string, string> = { "Message-ID": `<${m.key}@${email.split("@").pop()}>` }
          // A mail service refuses a known key with other content, so the key stands for the content too.
          if (env.MAIL_IDEMPOTENCY_HEADER)
            headers[env.MAIL_IDEMPOTENCY_HEADER] = await hash([m.key, m.to, subject, m.html].join("\n"))
          const error = await mailer.send({ from: { name, email }, to: m.to, subject, html: m.html, headers }).then(
            () => undefined,
            (e: Error) => new MailError(e, false),
          )
          await note(m, error)
        }),
      )
      void mailer.close().catch(() => {})
    }),
  )
  if (unnoted) throw unnoted
}

async function send(env: Env, to: string, subject: string, html: string, key: string) {
  let failed: MailError | undefined
  await deliver(env, [{ to, subject, html, key }], async (_, error) => {
    failed = error
  })
  if (failed) throw failed
}

export const sendConfirmation = (env: Env, email: string, token: string) =>
  send(
    env,
    email,
    "Confirm your Paperboat status updates",
    `<p>Confirm to get an email when Paperboat has an incident or planned maintenance.</p><p><a href="${origin(env)}/api/confirm?t=${token}">Confirm</a></p>`,
    `confirm-${token}-${Math.floor(Date.now() / 600_000)}`,
  )

const LEASE_MS = 300_000 // longer than a round can take, so two rounds never send the same mail
const A_ROUND = 20 // each mail is one write of its own, and the free plan gives a run 50
const DAY_MS = 86_400_000
const TRIES = 12
const waitMs = (tries: number) => Math.min(2 ** tries, 240) * 60_000 // about 20 hours in all: a daily limit is over by then

/** Stored with the incident update itself: one mail for each subscriber, whatever happens to the request after it. */
export const queueIncident = (env: Env, update: string, now: number) =>
  env.DB.prepare(
    "INSERT INTO mail_queue (update_id, token, queued, next_at) SELECT ?1, token, ?2, ?2 FROM subscribers WHERE confirmed = 1",
  ).bind(update, now)

type Due = Mail & { update: string; token: string; tries: number }

/** Sends what is due, a round a minute. Throws when mails wait for the mail server, which makes that one problem however many wait. */
export async function deliverMails(env: Env, now: number): Promise<void> {
  if (!mailEnabled(env)) return
  const db = env.DB
  const [, claimed] = await db.batch<{
    update_id: string
    token: string
    attempts: number
    email: string
    about: string
  }>([
    db
      .prepare("DELETE FROM mail_queue WHERE queued < ? OR token NOT IN (SELECT token FROM subscribers)")
      .bind(now - DAY_MS),
    db
      .prepare(
        "UPDATE mail_queue SET attempts = attempts + 1, next_at = ? WHERE rowid IN (SELECT rowid FROM mail_queue WHERE next_at <= ? ORDER BY next_at LIMIT ?) RETURNING update_id, token, attempts, " +
          "(SELECT email FROM subscribers s WHERE s.token = mail_queue.token) AS email, " +
          "(SELECT json_object('title', i.title, 'status', u.status, 'body', u.body) FROM incident_updates u JOIN incidents i ON i.id = u.incident_id WHERE u.id = mail_queue.update_id) AS about",
      )
      .bind(now + LEASE_MS, now, A_ROUND),
  ])
  const mails = claimed.results.map((r): Due => {
    const { title, status, body } = JSON.parse(r.about) as { title: string; status: string; body: string }
    return {
      update: r.update_id,
      token: r.token,
      tries: r.attempts,
      to: r.email,
      key: `inc-${r.update_id}-${r.token}`,
      subject: `[${status}] ${title}`,
      html:
        `<h2>${esc(title)}</h2><p><b>${esc(status)}</b></p><p>${esc(body).replace(/\n/g, "<br>")}</p>` +
        `<p><a href="${origin(env)}">${origin(env)}</a> · <a href="${origin(env)}/api/unsubscribe?t=${r.token}">Unsubscribe</a></p>`,
    }
  })
  let waits: MailError | undefined
  await deliver(env, mails, async (m, error) => {
    if (error && !error.refused) waits ??= error
    const over = !error || error.refused || (!error.untold && m.tries >= TRIES)
    const set = over
      ? db.prepare("DELETE FROM mail_queue WHERE update_id = ? AND token = ?").bind(m.update, m.token)
      : db
          .prepare("UPDATE mail_queue SET next_at = ?, attempts = ? WHERE update_id = ? AND token = ?")
          .bind(error.untold ? now : now + waitMs(m.tries), error.untold ? m.tries - 1 : m.tries, m.update, m.token)
    await set.run()
  })
  if (waits) throw waits
}

export const alertMailEnabled = (env: Env) => Boolean(server(env) && env.ALERT_MAIL_TO)

const since = (ms: number) => `${new Date(ms).toUTCString().slice(5, -7)} UTC` // a time, not an age: a repeated mail must be the same mail
/** One mail for everything that is due (lib/problems.ts): what is wrong now, or the morning list. */
export function sendProblems(env: Env, list: Problem[], kind: "now" | "morning") {
  const subject =
    kind === "now"
      ? `Paperboat: ${list[0].title}${list.length > 1 ? ` (and ${list.length - 1} more)` : ""}`
      : `Paperboat this morning: ${list.length} open`
  const page = env.ACCESS_TEAM && env.ACCESS_AUD ? `<p><a href="${origin(env)}/problems">All problems</a></p>` : ""
  const html =
    list
      .map(
        (p) =>
          `<p><b>${esc(p.title)}</b><br>${esc(p.detail)} Since ${since(p.since)}.${p.link ? ` <a href="${esc(p.link)}">Open</a>` : ""}</p>`,
      )
      .join("") + page
  return send(
    env,
    env.ALERT_MAIL_TO!,
    subject.slice(0, 200),
    html,
    `problems-${kind}-${list.map((p) => p.seq).join("-")}`.slice(0, 200),
  )
}
