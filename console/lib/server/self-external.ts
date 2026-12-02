import "server-only"
import { controlPlaneFetch, readCookie, relayCookies, sessionCookieNames } from "@/lib/server/control-plane"

/**
 * Tells the marketing site whether its visitor is signed in, so its nav shows Console or Get started
 * (tailscale.com's login.tailscale.com/admin/api/self/external design). Only the site's exact origin
 * gets an answer, and the answer is one boolean: no account details. It passes on the control plane's own
 * session-cookie renewal (any authenticated GET may rotate the session; dropping it would sign the visitor
 * out) and sets nothing else.
 */
export async function selfExternal(request: Request): Promise<Response> {
  const site = siteOrigin()
  const origin = request.headers.get("origin")
  if (!site || origin !== site) {
    return new Response(null, { status: 403, headers: { vary: "Origin", "cache-control": "no-store" } })
  }
  const headers = {
    "access-control-allow-origin": site,
    "access-control-allow-credentials": "true",
    vary: "Origin",
    "cache-control": "no-store",
  }
  const upstream = await me(request)
  const response = Response.json({ signed_in: upstream?.ok ?? false }, { headers })
  // Only a signed-in answer carries a renewal; cookies on a refusal or redirect are not passed on.
  if (upstream?.ok) relayCookies(upstream, response)
  return response
}

function siteOrigin(): string | undefined {
  try {
    const url = new URL(process.env.PAPERBOAT_SITE_URL ?? "")
    // Any other scheme has origin "null", which a sandboxed iframe's Origin: null would match.
    return url.protocol === "https:" || url.protocol === "http:" ? url.origin : undefined
  } catch {
    return undefined
  }
}

async function me(request: Request): Promise<Response | undefined> {
  // Forward only the session cookie: other console cookies (CSRF) say nothing about sign-in.
  const header = request.headers.get("cookie")
  const name = sessionCookieNames.find((candidate) => readCookie(header, candidate) !== undefined)
  if (!name) return undefined
  const cookie = `${name}=${readCookie(header, name)}`
  try {
    const upstream = await controlPlaneFetch("/v1/me", {
      headers: { accept: "application/json", cookie },
      signal: request.signal,
    })
    await upstream.body?.cancel()
    return upstream
  } catch {
    return undefined
  }
}
