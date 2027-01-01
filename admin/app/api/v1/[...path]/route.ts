import { type NextRequest, NextResponse } from "next/server"
import {
  controlPlaneFetch,
  adminOrigin,
  csrfCookie,
  csrfCookieHeader,
  isSameOrigin,
  readCookie,
  sessionCookie,
} from "@/lib/server/control-plane"
import { outageOver, reportOutage } from "@/lib/outage-report"
import { consoleClientIpHeaders } from "@/lib/client-ip"

// The panel talks to the operator and admin APIs only, and on a server with its own accounts to the few sign-in
// requests below; everything else on the control plane stays out of reach.
const allowedRoots = new Set(["operator", "admin"])
const signInRoutes =
  /^auth\/(options|password\/forgot|links\/(inspect|use)|providers\/[A-Za-z0-9_-]{1,64}\/(start|callback))$/
const segment = /^[A-Za-z0-9._:~%-]{1,256}$/
const forwardedRequestHeaders = ["content-type", "accept", "idempotency-key", "operator-target", "operator-reason"]
const forwardedResponseHeaders = ["content-type", "request-id", "correlation-id", "support-reference", "retry-after"]
const sessionSeconds = 8 * 60 * 60

async function relay(request: NextRequest, { params }: { params: Promise<{ path: string[] }> }) {
  const { path } = await params
  const signingIn = signInRoutes.test(path.join("/"))
  // Public, and what says whether this app may report errors (lib/reporting.ts).
  const configuration = request.method === "GET" && path.join("/") === "client-configuration"
  if (
    path.length === 0 ||
    !(allowedRoots.has(path[0]) || signingIn || configuration) ||
    !path.every((part) => segment.test(part) && part !== "..")
  ) {
    return NextResponse.json({ error: { code: "not_found", message: "Not found." } }, { status: 404 })
  }
  const unsafe = request.method !== "GET" && request.method !== "HEAD"
  if (unsafe && !isSameOrigin(request)) {
    return NextResponse.json(
      {
        error: {
          code: "origin_failed",
          message: "This request didn’t come from the admin panel. Reload the panel and try again.",
        },
      },
      { status: 403 },
    )
  }
  const cookies = request.headers.get("cookie")
  // The server counts sign-in tries and applies the admins' address rule by the visitor's address, not the panel's.
  const headers = new Headers({ origin: adminOrigin(), ...consoleClientIpHeaders(request.headers) })
  for (const name of forwardedRequestHeaders) {
    const value = request.headers.get(name)
    if (value) headers.set(name, value)
  }
  const session = readCookie(cookies, sessionCookie)
  // A sign-in also carries the cookie that binds a provider's answer to this browser; the origin holds only the panel's.
  if (signingIn && cookies) headers.set("cookie", cookies)
  else if (session) headers.set("cookie", `${sessionCookie}=${session}`)
  const csrf = readCookie(cookies, csrfCookie)
  if (unsafe && csrf) headers.set("x-csrf-token", csrf)

  const target = `/v1/${path.map(encodeURIComponent).join("/")}${request.nextUrl.search}`
  let upstream: Response
  let received: ArrayBuffer | null
  try {
    upstream = await controlPlaneFetch(target, {
      method: request.method,
      headers,
      body: unsafe ? await request.arrayBuffer() : undefined,
    })
    // Read here: a server that restarts mid-answer is the same outage as one that never answers, not a fault of the page.
    received = upstream.status === 204 ? null : await upstream.arrayBuffer()
  } catch (error) {
    const reference = `support_${crypto.randomUUID()}`
    if (!request.signal.aborted) reportOutage("admin-relay", error, reference) // the browser going away is not an outage
    return NextResponse.json(
      {
        error: {
          code: "control_plane_unreachable",
          message: "The control plane did not answer.",
          support_reference: reference,
        },
      },
      { status: 502, headers: { "support-reference": reference } },
    )
  }
  outageOver("admin-relay")

  // What opens an operator session answers with its CSRF token.
  const signIn =
    request.method === "POST" &&
    /^(operator\/(login|setup|passkeys\/sign-in|mfa\/(verify|enroll\/confirm))|auth\/links\/use|auth\/providers\/[^/]+\/callback)$/.test(
      path.join("/"),
    )
  const signOut = request.method === "POST" && path.join("/") === "operator/logout"
  let body: BodyInit | null = received
  let csrfToken: string | undefined
  if (signIn && upstream.ok) {
    // The CSRF token goes into an HttpOnly cookie; the page never sees it.
    const parsed = JSON.parse(new TextDecoder().decode(body as ArrayBuffer)) as { data?: { csrf_token?: string } }
    csrfToken = parsed.data?.csrf_token
    if (parsed.data) delete parsed.data.csrf_token
    body = JSON.stringify(parsed)
  }
  const response = new NextResponse(body, { status: upstream.status })
  for (const name of forwardedResponseHeaders) {
    const value = upstream.headers.get(name)
    if (value) response.headers.set(name, value)
  }
  response.headers.set("cache-control", "no-store")
  for (const cookie of upstream.headers.getSetCookie()) response.headers.append("set-cookie", cookie)
  if (csrfToken) response.headers.append("set-cookie", csrfCookieHeader(csrfToken, sessionSeconds))
  // Only once the session is over: without its CSRF token a living one can do nothing, not even end.
  if (signOut && upstream.ok) response.headers.append("set-cookie", csrfCookieHeader("", 0))
  return response
}

export { relay as GET, relay as POST, relay as PUT, relay as PATCH, relay as DELETE }
