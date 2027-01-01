import { type NextRequest, NextResponse } from "next/server"
import { readCookie } from "@/lib/control-plane"
import { controlPlaneFetch, adminOrigin, isSameOrigin, sessionCookie } from "@/lib/server/control-plane"
import { statusProvider, StatusProviderError } from "@/lib/server/status-provider"
import { outageOver, reportOutage } from "@/lib/outage-report"

// The panel's Status page and Problems page behind the operator session. Every call goes through statusProvider, so swapping the status page
// provider does not touch this route's callers. Optional: without a connected provider the panel says so instead of failing.
const id = /^[\w-]{1,64}$/
const err = (status: number, code: string, message: string) =>
  NextResponse.json({ error: { code, message } }, { status })

async function relay(request: NextRequest, { params }: { params: Promise<{ path: string[] }> }) {
  const { path } = await params
  const [head, a, b] = path
  const post = request.method === "POST"
  const route =
    !post && path.length === 1 && head === "state"
      ? "state"
      : !post && path.length === 1 && head === "problems"
        ? "problems"
        : post && path.length === 3 && head === "problems" && b === "mute" && /^\d{1,15}$/.test(a)
          ? "muteProblem"
          : post && path.length === 1 && head === "incidents"
            ? "createIncident"
            : post && path.length === 3 && head === "incidents" && b === "updates" && id.test(a)
              ? "updateIncident"
              : post && path.length === 1 && head === "maintenance"
                ? "createMaintenance"
                : post && path.length === 3 && head === "maintenance" && b === "cancel" && id.test(a)
                  ? "cancelMaintenance"
                  : null
  if (!route) return err(404, "not_found", "Not found.")
  if (post && !isSameOrigin(request))
    return err(403, "origin_failed", "This request didn’t come from the admin panel. Reload the panel and try again.")

  const session = readCookie(request.headers.get("cookie"), sessionCookie)
  if (!session) return err(401, "unauthenticated", "Sign in again.")
  let role: string | undefined
  let mfa: string | undefined
  try {
    const me = await controlPlaneFetch("/v1/operator/me", {
      headers: { origin: adminOrigin(), cookie: `${sessionCookie}=${session}` },
    })
    const data = me.ok ? ((await me.json()) as { data?: { role?: string; mfa?: string } }).data : undefined
    role = data?.role
    mfa = data?.mfa
  } catch (error) {
    reportOutage("admin-status-me", error)
    return err(502, "control_plane_unreachable", "The control plane did not answer.")
  }
  outageOver("admin-status-me")
  if (!role || mfa !== "verified") return err(401, "unauthenticated", "Sign in again.")
  if (role !== "admin" && role !== "operations")
    return err(403, "forbidden", "This role cannot use the status service.")

  if (!statusProvider.configured()) {
    return route === "state" || route === "problems"
      ? NextResponse.json({ data: { configured: false } })
      : err(503, "status_not_configured", "The status page is not set up for this panel.")
  }
  try {
    const input = post ? await request.json().catch(() => ({})) : undefined
    const key = request.headers.get("idempotency-key") ?? undefined
    const out =
      route === "state"
        ? { configured: true, ...((await statusProvider.state()) as object) }
        : route === "problems"
          ? { configured: true, ...((await statusProvider.problems()) as object) }
          : route === "muteProblem"
            ? await statusProvider.muteProblem(a, input)
            : route === "createIncident"
              ? await statusProvider.createIncident(input, key)
              : route === "updateIncident"
                ? await statusProvider.updateIncident(a, input, key)
                : route === "createMaintenance"
                  ? await statusProvider.createMaintenance(input)
                  : await statusProvider.cancelMaintenance(a)
    outageOver("admin-status-provider")
    return NextResponse.json({ data: out }, { headers: { "cache-control": "no-store" } })
  } catch (error) {
    // The status page's own outage (its API down or answering a fault) is ours to fix; a 4xx is the operator's input.
    if (error instanceof StatusProviderError) {
      if (error.status >= 500) reportOutage("admin-status-provider", error)
      else outageOver("admin-status-provider") // it answered
      return err(error.status, "status_failed", error.message)
    }
    throw error // Next's onRequestError reports it
  }
}

export { relay as GET, relay as POST }
