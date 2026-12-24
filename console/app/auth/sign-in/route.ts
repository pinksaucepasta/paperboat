import {
  consoleOrigin,
  controlPlaneFetch,
  cookieAttributes,
  maintenancePage,
  redirectUri,
  relayCookies,
} from "@/lib/server/control-plane"
import { safeReturnPath } from "@/lib/return-path"
import { consoleClientIpHeaders } from "@/lib/client-ip"
import { connection } from "next/server"
import { outageOver, reportOutage } from "@/lib/outage-report"
import { traceFrom } from "@/lib/error-reference"
import { maintenanceFrom } from "@/lib/maintenance"

export async function GET(request: Request): Promise<Response> {
  // Every sign-in needs a fresh WorkOS state; never prerender this redirect.
  await connection()
  const clientId = process.env.WORKOS_CLIENT_ID
  if (!clientId) return failed()
  const returnTo = safeReturnPath(new URL(request.url).searchParams.get("return_to"))
  try {
    const stateResponse = await controlPlaneFetch("/v1/auth/workos/state", { headers: consoleClientIpHeaders(request.headers) })
    if (await maintenanceFrom(stateResponse)) return maintenancePage(returnTo)
    const body = stateResponse.ok ? ((await stateResponse.json()) as { data?: { state?: string } }) : undefined
    const state = body?.data?.state
    if (!state) {
      const { reference } = traceFrom(stateResponse)
      if (stateResponse.status >= 500) reportOutage("auth-sign-in", null, reference)
      return failed(reference)
    }
    outageOver("auth-sign-in") // only a usable answer ends the streak: a garbage 200 throws above and is a failure

    const authorize = new URL("https://api.workos.com/user_management/authorize")
    authorize.searchParams.set("client_id", clientId)
    authorize.searchParams.set("redirect_uri", redirectUri())
    authorize.searchParams.set("response_type", "code")
    authorize.searchParams.set("provider", "authkit")
    authorize.searchParams.set("state", state)
    // ?reauth=1: an irreversible action (deleting the account) needs a real sign-in now, not a
    // reused WorkOS session; max_age=0 makes AuthKit ask again.
    if (new URL(request.url).searchParams.get("reauth") === "1") authorize.searchParams.set("max_age", "0")

    const response = new Response(null, { status: 302, headers: { location: authorize.toString() } })
    relayCookies(stateResponse, response)
    // No return_to keeps a pb-return set by sign-out (account switch); the callback clears it after use.
    if (returnTo) response.headers.append("set-cookie", `pb-return=${encodeURIComponent(returnTo)}; ${cookieAttributes("/auth", 600)}`)
    response.headers.set("cache-control", "no-store")
    return response
  } catch (error) {
    reportOutage("auth-sign-in", error)
    return failed()
  }
}

function failed(reference?: string): Response {
  const url = new URL("/auth/failed", consoleOrigin())
  if (reference) url.searchParams.set("ref", reference)
  return Response.redirect(url, 302)
}
