import "server-only"
import { controlPlaneFetch } from "@/lib/server/control-plane"

/**
 * Tells the marketing site whether its visitor is signed in, so its nav shows Console or Get started
 * (tailscale.com's login.tailscale.com/admin/api/self/external design). Only the site's exact origin
 * gets an answer, and the answer is one boolean: no account details, no cookies set.
 */
export async function selfExternal(request: Request): Promise<Response> {
  const site = siteOrigin()
  const origin = request.headers.get("origin")
  if (!site || origin !== site) return new Response(null, { status: 403, headers: { "cache-control": "no-store" } })
  const headers = {
    "access-control-allow-origin": site,
    "access-control-allow-credentials": "true",
    vary: "Origin",
    "cache-control": "no-store",
  }
  return Response.json({ signed_in: await signedIn(request) }, { headers })
}

function siteOrigin(): string | undefined {
  try {
    return new URL(process.env.PAPERBOAT_SITE_URL ?? "").origin
  } catch {
    return undefined
  }
}

async function signedIn(request: Request): Promise<boolean> {
  const cookie = request.headers.get("cookie")
  if (!cookie) return false
  try {
    const upstream = await controlPlaneFetch("/v1/me", {
      headers: { accept: "application/json", cookie },
      signal: request.signal,
    })
    await upstream.body?.cancel()
    return upstream.ok
  } catch {
    return false
  }
}
