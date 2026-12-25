import { esc } from "./mail.ts"
import type { Problem } from "./problems.ts"
import type { ProblemsView } from "./hub.ts"
import type { Env } from "./types.ts"

const CERTS_FOR = 3_600_000
let certs: { url: string; at: number; keys: (JsonWebKey & { kid?: string })[] } | undefined
const bytes = (s: string) => Uint8Array.from(atob(s.replace(/-/g, "+").replace(/_/g, "/")), (c) => c.charCodeAt(0))
const part = (s: string) => JSON.parse(new TextDecoder().decode(bytes(s))) as Record<string, unknown>

/**
 * Who Cloudflare Access let in: null when Access is not set up here (the page does not exist), "" when its token is missing or wrong.
 * The token is checked although Access already did: the Worker's other addresses do not pass through Access.
 * https://developers.cloudflare.com/cloudflare-one/access-controls/applications/http-apps/authorization-cookie/validating-json/
 */
export async function accessUser(request: Request, env: Env, now: number): Promise<string | null> {
  if (!env.ACCESS_AUD || !env.ACCESS_TEAM || !/^[a-z0-9-]{1,63}$/.test(env.ACCESS_TEAM)) return null
  const issuer = `https://${env.ACCESS_TEAM}.cloudflareaccess.com`,
    token = (request.headers.get("cf-access-jwt-assertion") ?? "").split(".")
  if (token.length !== 3) return ""
  try {
    const head = part(token[0]),
      claims = part(token[1])
    const aud = Array.isArray(claims.aud) ? claims.aud : [claims.aud]
    if (
      head.alg !== "RS256" ||
      claims.iss !== issuer ||
      !aud.includes(env.ACCESS_AUD) ||
      typeof claims.exp !== "number" ||
      claims.exp * 1000 <= now ||
      (typeof claims.nbf === "number" && claims.nbf * 1000 > now + 60_000)
    )
      return ""
    const url = `${issuer}/cdn-cgi/access/certs`
    if (
      certs?.url !== url ||
      now - certs.at > CERTS_FOR ||
      (!certs.keys.some((k) => k.kid === head.kid) && now - certs.at > 60_000)
    ) {
      const res = await fetch(url, { signal: AbortSignal.timeout(5000) })
      if (!res.ok) throw new Error(`access certs ${res.status}`)
      certs = { url, at: now, keys: ((await res.json()) as { keys: JsonWebKey[] }).keys }
    }
    const jwk = certs.keys.find((k) => k.kid === head.kid)
    if (!jwk) return ""
    const key = await crypto.subtle.importKey("jwk", jwk, { name: "RSASSA-PKCS1-v1_5", hash: "SHA-256" }, false, [
      "verify",
    ])
    const ok = await crypto.subtle.verify(
      "RSASSA-PKCS1-v1_5",
      key,
      bytes(token[2]),
      new TextEncoder().encode(`${token[0]}.${token[1]}`),
    )
    return ok ? String(claims.email || claims.sub || "signed in") : ""
  } catch (e) {
    console.error("status access", e instanceof Error ? e.message : e)
    return ""
  }
}

const ago = (ms: number) => {
  const m = Math.max(0, Math.round(ms / 60_000))
  return m < 1 ? "now" : m < 60 ? `${m} min` : m < 2880 ? `${Math.round(m / 60)} h` : `${Math.round(m / 1440)} days`
}
const row = (color: string, title: string, note: string, right: string) =>
  `<li><i class="${color}"></i><div>${title}<small>${note}</small></div><span>${right}</span></li>`

/** The same list as the admin panel's Problems page, in one file with no script: it must open when everything else is down. */
export function problemsPage(v: ProblemsView): Response {
  const mute = (p: Problem) =>
    `<form method="post"><input type="hidden" name="seq" value="${p.seq}"><input type="hidden" name="muted" value="${p.muted ? 0 : 1}"><button>${p.muted ? "Mail again" : "Stop mails"}</button></form>`
  const name = (p: Problem) => (p.link ? `<a href="${esc(p.link)}">${esc(p.title)}</a>` : esc(p.title))
  const late =
    v.now - v.at > 180_000 ? `<p class="late">Last checked ${ago(v.now - v.at)} ago. This list may be old.</p>` : ""
  const html = `<!doctype html><html lang="en"><meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1"><meta name="robots" content="noindex"><meta http-equiv="refresh" content="60"><title>Problems - Paperboat</title><style>
:root{color-scheme:light dark;--line:#8883;--dim:#777;--red:#c0392b;--amber:#c77d0a;--green:#1f7a3a}*{box-sizing:border-box}body{margin:0 auto;max-width:860px;padding:24px 16px;font:15px/1.4 system-ui,sans-serif}
h1{font-size:22px;margin:0}h2{font-size:15px;margin:26px 0 0;padding-bottom:8px;border-bottom:1px solid var(--line)}p,small,span{color:var(--dim)}small{display:block;font-size:13px}ul{list-style:none;margin:0;padding:0}
li{display:grid;grid-template-columns:14px 1fr auto;gap:10px;align-items:center;padding:9px 0;border-bottom:1px solid var(--line);overflow-wrap:anywhere}i{width:8px;height:8px;border-radius:50%}.red{background:var(--red)}.amber{background:var(--amber)}.green{background:var(--green)}
span{font-size:13px;white-space:nowrap;display:flex;gap:10px;align-items:center}button{font:inherit;background:none;border:1px solid var(--line);border-radius:6px;padding:3px 9px;color:inherit;cursor:pointer}form{margin:0}.late{color:var(--red)}</style>
<h1>Problems</h1><p>${v.open.length ? `${v.open.length} open.` : "Nothing is wrong right now."}</p>${late}
${v.open.length ? `<h2>Open now</h2><ul>${v.open.map((p) => row(p.level === "now" ? "red" : "amber", name(p), esc(p.detail), `${ago(v.now - p.since)} ${mute(p)}`)).join("")}</ul>` : ""}
<h2>Everything we watch</h2><ul>${v.watched.map((g) => row(g.open ? "red" : "green", esc(g.title), g.rows.map((r) => `${esc(r.name)}: ${esc([r.note, r.seen === null ? "never" : ago(v.now - r.seen) + (v.now - r.seen < 60_000 ? "" : " ago")].filter(Boolean).join(", "))}`).join("<br>"), esc(g.note))).join("")}</ul>
${v.fixed.length ? `<h2>Fixed today</h2><ul>${v.fixed.map((p) => row("green", name(p), esc(p.detail), `lasted ${ago(p.ended! - p.since)}`)).join("")}</ul>` : ""}`
  // same-origin, not no-referrer: with that one a browser sends "Origin: null" on the form below, which the route refuses.
  return new Response(html, {
    headers: {
      "content-type": "text/html; charset=utf-8",
      "cache-control": "no-store",
      "x-frame-options": "DENY",
      "referrer-policy": "same-origin",
      "content-security-policy":
        "default-src 'none'; style-src 'unsafe-inline'; form-action 'self'; base-uri 'none'; frame-ancestors 'none'",
    },
  })
}
