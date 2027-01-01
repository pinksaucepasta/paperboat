import "server-only"
import { serverOrigin } from "@/lib/control-plane"
import { withDeadline } from "@/lib/deadline"

/** The operator session cookie is issued by the control plane; the panel only relays it. */
export const sessionCookie = "pb-operator-session"
/** The CSRF token the control plane returns at sign-in lives here, out of reach of page scripts. */
export const csrfCookie = "pb-admin-csrf"

const requestTimeoutMs = 10_000

/** The panel's own browser-facing origin; it must also be the control plane's PAPERBOAT_ADMIN_ORIGIN. */
export function adminOrigin(): string {
  const configured = process.env.ADMIN_ORIGIN
  if (!configured) throw new Error("ADMIN_ORIGIN is required")
  return new URL(configured).origin
}

export function controlPlaneFetch(pathAndQuery: string, init: RequestInit = {}): Promise<Response> {
  return fetch(new URL(pathAndQuery, `${serverOrigin("ADMIN_PAPERBOAT_SERVER_URL")}/`), {
    ...init,
    cache: "no-store",
    redirect: "manual",
    signal: withDeadline(init.signal, requestTimeoutMs),
  })
}

export function isSameOrigin(request: Request): boolean {
  return request.headers.get("origin") === adminOrigin()
}

/** The CSRF cookie's attributes: HttpOnly, Strict, scoped to the operator session's lifetime. */
export function csrfCookieHeader(value: string, maxAgeSeconds: number): string {
  const secure = adminOrigin().startsWith("https:") ? "; Secure" : ""
  return `${csrfCookie}=${value}; Path=/; HttpOnly; SameSite=Strict; Max-Age=${maxAgeSeconds}${secure}`
}
