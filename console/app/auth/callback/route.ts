import { readCookie } from "@/lib/control-plane"
import {
  consoleOrigin,
  controlPlaneFetch,
  cookieAttributes,
  maintenancePage,
  redirectUri,
  relayCookies,
} from "@/lib/server/control-plane"
import { safeReturnPath } from "@/lib/return-path"
import { callbackRetry, callbackRetryPage } from "@/lib/auth-retry"
import { consoleClientIpHeaders } from "@/lib/client-ip"
import { outageOver, reportOutage } from "@/lib/outage-report"
import { traceFrom } from "@/lib/error-reference"
import { maintenanceFrom } from "@/lib/maintenance"

export async function GET(request: Request): Promise<Response> {
  const params = new URL(request.url).searchParams
  const code = params.get("code")
  const state = params.get("state")
  if (!code || !state) return redirect("/auth/failed")

  const cookie = request.headers.get("cookie")
  let callback: Response
  try {
    callback = await controlPlaneFetch("/v1/auth/workos/callback", {
      method: "POST",
      headers: {
        "content-type": "application/json",
        cookie: cookie ?? "",
        origin: consoleOrigin(),
        ...consoleClientIpHeaders(request.headers),
      },
      body: JSON.stringify({ code, state, redirect_uri: redirectUri() }),
    })
  } catch (error) {
    reportOutage("auth-callback", error)
    return redirect("/auth/failed")
  }
  const stored = readCookie(cookie, "pb-return")
  let returnTo: string | undefined
  try {
    returnTo = stored ? safeReturnPath(decodeURIComponent(stored)) : undefined
  } catch {
    // A broken cookie says nothing; it is cleared below.
  }
  // The code was not used, but it is too old once maintenance is over: that page starts a new sign-in.
  if (await maintenanceFrom(callback)) return maintenancePage(returnTo)
  const refusal = callback.ok ? undefined : await refusalOf(callback)
  // A fault the server answered is its own to report, under the reference the failed page shows. A proxy's 502 names neither
  // that nor a request: the server is down.
  if (callback.status >= 500 && !refusal?.reference && !refusal?.requestId) reportOutage("auth-callback", null)
  else outageOver("auth-callback")

  // The rate limit runs before the code is exchanged, so the same code can be tried again.
  if (callback.status === 429) {
    const retry = callbackRetry(new URL(request.url), callback.headers.get("retry-after"))
    if (retry) {
      return new Response(callbackRetryPage(retry.location, retry.delaySeconds), {
        status: 503,
        headers: {
          "content-type": "text/html; charset=utf-8",
          "cache-control": "no-store",
          "referrer-policy": "no-referrer",
          "retry-after": String(retry.delaySeconds),
        },
      })
    }
  }

  const response = redirect(callback.ok ? returnTo || "/" : failurePath(refusal, returnTo))
  relayCookies(callback, response)
  response.headers.append("set-cookie", `pb-return=; ${cookieAttributes("/auth", 0)}`)
  response.headers.set("referrer-policy", "no-referrer")
  return response
}

/** What the server's failed answer says: the refusal code (a banned account, a blocked network) and its support reference. */
async function refusalOf(callback: Response): Promise<{ code?: unknown; reference?: string; requestId?: string }> {
  const body = (await callback
    .clone()
    .json()
    .catch(() => null)) as { error?: { code?: unknown; support_reference?: unknown; request_id?: unknown } } | null
  return { code: body?.error?.code, ...traceFrom(callback, body?.error) }
}

/** A failed sign-in says which refusal it was and always carries the server's support reference. */
function failurePath(refusal?: { code?: unknown; reference?: string }, returnTo?: string): string {
  const query = new URLSearchParams()
  if (refusal?.code === "company_account_first")
    return `/auth/failed?${new URLSearchParams({ reason: refusal.code, return_to: returnTo ?? "/" })}`
  if (refusal?.code === "account_banned" || refusal?.code === "ip_blocked") query.set("reason", refusal.code)
  if (refusal?.reference) query.set("ref", refusal.reference)
  return query.size ? `/auth/failed?${query}` : "/auth/failed"
}

function redirect(path: string): Response {
  return new Response(null, {
    status: 302,
    headers: { location: new URL(path, consoleOrigin()).toString(), "cache-control": "no-store" },
  })
}
