import {
  consoleOrigin,
  controlPlaneFetch,
  csrfCredentials,
  isSameOrigin,
  cookieAttributes,
  maintenancePage,
  RefusedByMaintenance,
  relayCookies,
} from "@/lib/server/control-plane"
import { maintenanceFrom } from "@/lib/maintenance"
import { safeReturnPath } from "@/lib/return-path"

const workosLogout = { origin: "https://api.workos.com", pathname: "/user_management/sessions/logout" }

export async function POST(request: Request): Promise<Response> {
  if (!isSameOrigin(request)) return failed()
  const home = new URL("/", consoleOrigin()).toString()
  // return_to (a console path): the next sign-in lands there; used to switch accounts on the edge's login page.
  const returnTo = safeReturnPath((await request.formData().catch(() => null))?.get("return_to") as string | null)
  const withReturn = (response: Response) => {
    if (returnTo)
      response.headers.append(
        "set-cookie",
        `pb-return=${encodeURIComponent(returnTo)}; ${cookieAttributes("/auth", 600)}`,
      )
    return response
  }
  try {
    const csrf = await csrfCredentials(request.headers.get("cookie") ?? "")
    // Without a CSRF token the session is already gone; there is nothing left to revoke.
    if (!csrf) return withReturn(new Response(null, { status: 303, headers: { location: home } }))
    const logout = await controlPlaneFetch("/v1/auth/logout", {
      method: "POST",
      headers: { cookie: csrf.cookie, origin: consoleOrigin(), "x-csrf-token": csrf.token },
    })
    if (await maintenanceFrom(logout)) return maintenancePage(returnTo)
    if (!logout.ok) return withReturn(failed())
    const body = (await logout.json()) as { data?: { logout_url?: string } }
    const provider = body.data?.logout_url ? URL.parse(body.data.logout_url) : null
    const location =
      provider?.origin === workosLogout.origin && provider.pathname === workosLogout.pathname
        ? provider.toString()
        : home
    const response = new Response(null, { status: 303, headers: { location, "cache-control": "no-store" } })
    relayCookies(logout, response)
    return withReturn(response)
  } catch (error) {
    if (error instanceof RefusedByMaintenance) return maintenancePage(returnTo)
    return withReturn(failed())
  }
}

function failed(): Response {
  const location = new URL("/auth/sign-out-failed", consoleOrigin()).toString()
  return new Response(null, { status: 303, headers: { location, "cache-control": "no-store" } })
}
