/** G-02: a sign-in callback the API refused with 429 retries on its own instead of dead-ending. */
export const maxCallbackRetries = 5

/** The next attempt's address and wait, or undefined once retries are spent. */
export function callbackRetry(
  url: URL,
  retryAfter: string | null,
): { location: string; delaySeconds: number } | undefined {
  const attempt = Number.parseInt(url.searchParams.get("attempt") ?? "0", 10) || 0
  if (attempt >= maxCallbackRetries) return undefined
  const backoff = 2 ** attempt + Math.random()
  const told = Number.parseInt(retryAfter ?? "", 10)
  const delaySeconds = Math.min(60, Math.ceil(Math.max(backoff, Number.isFinite(told) ? told : 0)))
  const next = new URLSearchParams()
  for (const name of ["code", "state"]) {
    const value = url.searchParams.get(name)
    if (value) next.set(name, value)
  }
  next.set("attempt", String(attempt + 1))
  return { location: `/auth/callback?${next}`, delaySeconds }
}

const escapeHtml = (value: string) =>
  value.replace(
    /[&<>"']/g,
    (c) => ({ "&": "&amp;", "<": "&lt;", ">": "&gt;", '"': "&quot;", "'": "&#39;" })[c] as string,
  )

export function callbackRetryPage(location: string, delaySeconds: number): string {
  const href = escapeHtml(location)
  return `<!doctype html><html lang="en"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1"><meta name="referrer" content="no-referrer"><meta http-equiv="refresh" content="${delaySeconds};url=${href}"><title>Signing you in…</title><style>body{margin:0;min-height:100vh;display:grid;place-items:center;background:#0b0b0f;color:#fff;font:16px/1.5 system-ui,sans-serif;text-align:center}a{color:#9ab4ff}</style></head><body><main><h1>Signing you in…</h1><p>Lots of people are signing in right now. We’ll try again in ${delaySeconds} seconds.</p><p><a href="${href}">Try now</a></p></main></body></html>`
}
