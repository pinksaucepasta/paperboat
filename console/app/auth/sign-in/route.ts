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
import { consoleClientIpHeaders } from "@/lib/client-ip"
import { connection } from "next/server"
import { outageOver, reportOutage } from "@/lib/outage-report"
import { traceFrom } from "@/lib/error-reference"
import { publicConfig } from "@/lib/runtime-config"
import { maintenanceFrom } from "@/lib/maintenance"

export async function GET(request: Request): Promise<Response> {
  // Every sign-in needs a fresh WorkOS state; never prerender this redirect.
  await connection()
  const params = new URL(request.url).searchParams
  const returnTo = safeReturnPath(params.get("return_to"))
  try {
    const config = await controlPlaneFetch("/v1/client-configuration")
    if (await maintenanceFrom(config)) return maintenancePage(returnTo)
    if (!config.ok) return refused(config)
    if (await ownAccounts(config)) {
      outageOver("auth-sign-in")
      return ownSignIn(request, returnTo)
    }
    const clientId = process.env.WORKOS_CLIENT_ID
    if (!clientId) return failed()
    // ?team=: the team's page (/login/team/<id>) sends the people of a SAML team to their company. Only that page: a link
    // on another site must not sign its visitor in at a company of its choosing.
    const team = request.headers.get("sec-fetch-site") === "same-origin" ? params.get("team") : null
    const organization = team ? await organizationOf(team, request) : undefined
    if (team && !organization) return failed()
    const stateResponse = await controlPlaneFetch("/v1/auth/workos/state", {
      headers: consoleClientIpHeaders(request.headers),
    })
    if (await maintenanceFrom(stateResponse)) return maintenancePage(returnTo)
    const body = stateResponse.ok ? ((await stateResponse.json()) as { data?: { state?: string } }) : undefined
    const state = body?.data?.state
    if (!state) return refused(stateResponse)
    outageOver("auth-sign-in") // only a usable answer ends the streak: a garbage 200 throws above and is a failure

    const authorize = new URL("https://api.workos.com/user_management/authorize")
    authorize.searchParams.set("client_id", clientId)
    authorize.searchParams.set("redirect_uri", redirectUri())
    authorize.searchParams.set("response_type", "code")
    if (organization) authorize.searchParams.set("organization_id", organization)
    else authorize.searchParams.set("provider", "authkit")
    authorize.searchParams.set("state", state)
    // ?reauth=1: an irreversible action (deleting the account) needs a real sign-in now, not a
    // reused WorkOS session; max_age=0 makes AuthKit ask again.
    if (params.get("reauth") === "1") authorize.searchParams.set("max_age", "0")

    const response = new Response(null, { status: 302, headers: { location: authorize.toString() } })
    relayCookies(stateResponse, response)
    // No return_to keeps a pb-return set by sign-out (account switch); the callback clears it after use.
    if (returnTo)
      response.headers.append(
        "set-cookie",
        `pb-return=${encodeURIComponent(returnTo)}; ${cookieAttributes("/auth", 600)}`,
      )
    response.headers.set("cache-control", "no-store")
    return response
  } catch (error) {
    reportOutage("auth-sign-in", error)
    return failed()
  }
}

/** The team's organization at the hosted sign-in, when it signs in with SAML. */
async function organizationOf(team: string, request: Request): Promise<string | undefined> {
  const answer = await controlPlaneFetch(`/v1/auth/teams/${encodeURIComponent(team)}/start`, {
    method: "POST",
    headers: {
      "content-type": "application/json",
      origin: consoleOrigin(),
      ...consoleClientIpHeaders(request.headers),
    },
    body: JSON.stringify({ account: "work" }),
  })
  if (!answer.ok) return undefined
  return ((await answer.json()) as { data?: { organization?: string } }).data?.organization
}

/** Whether this server signs people in itself: `own_accounts` in the features of its client configuration. */
async function ownAccounts(config: Response): Promise<boolean> {
  const body = (await config.json()) as { data?: { features?: string[] } }
  return body.data?.features?.includes("own_accounts") ?? false
}

/** The failed page for an answer that cannot start a sign-in, with the server's reference. */
function refused(response: Response): Response {
  const { reference, requestId } = traceFrom(response)
  // The server reports the fault it answered; a proxy's 502 names neither, and the server is down.
  if (response.status >= 500 && !reference && !requestId) reportOutage("auth-sign-in", null)
  return failed(reference)
}

/** The path a pb-return cookie holds; a broken one says nothing, and is cleared like any other. */
function returnPathOfCookie(stored: string | undefined) {
  try {
    return stored ? safeReturnPath(decodeURIComponent(stored)) : undefined
  } catch {
    return undefined
  }
}

/** On to the console's own sign-in page. A sign-out that asked to come back somewhere left the pb-return cookie. */
function ownSignIn(request: Request, returnTo: string | undefined): Response {
  const stored = readCookie(request.headers.get("cookie"), "pb-return")
  const url = new URL("/login", consoleOrigin())
  const back = returnTo ?? returnPathOfCookie(stored)
  if (back) url.searchParams.set("return_to", back)
  if (new URL(request.url).searchParams.get("reauth") === "1") url.searchParams.set("reauth", "1")
  const response = new Response(null, {
    status: 302,
    headers: { location: url.toString(), "cache-control": "no-store" },
  })
  if (stored) response.headers.append("set-cookie", `pb-return=; ${cookieAttributes("/auth", 0)}`)
  return response
}

function failed(reference?: string): Response {
  const url = new URL(publicConfig().selfHosted ? "/login/failed" : "/auth/failed", consoleOrigin())
  if (reference) url.searchParams.set("ref", reference)
  return Response.redirect(url, 302)
}
