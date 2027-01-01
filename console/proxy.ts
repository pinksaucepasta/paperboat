import { NextResponse, type NextRequest } from "next/server"
import { isDocumentNavigation } from "@/lib/auth-gate"
import { headersWithPath, isOpenPath, signInUrl } from "@/lib/gate"
import { consoleOrigin, sessionCookieNames } from "@/lib/server/control-plane"

/** Reached without a session. */
const open = [
  // Sign-in and what leads to it. /setup and /link check their one-time links themselves.
  "/auth/*",
  "/login*",
  "/setup",
  "/link",
  // A shared recording's page, which asks for sign-in only when its share does.
  "/r/*",
  // Files the signed-out pages load.
  "/terminal/*",
  "/environment-vault/*",
  "/icon.svg",
  "/runtime-config.js",
  "/third-party-notices.txt",
  "/third-party-notices-go.txt",
]

const hasSession = (request: NextRequest) => sessionCookieNames.some((name) => request.cookies.has(name))

// The page's address sends an ended session back here after sign-in (WithSession).
const passOn = (request: NextRequest) =>
  NextResponse.next({ request: { headers: headersWithPath(request.headers, request.nextUrl) } })

// An RSC fetch, prefetch or server action starts no sign-in: a plain 401 makes the router
// load the whole page instead, which then redirects once.
const refuse = () => new NextResponse(null, { status: 401, headers: { "cache-control": "no-store" } })

const toSignIn = (request: NextRequest) =>
  NextResponse.redirect(signInUrl("/auth/sign-in", consoleOrigin(), request.nextUrl))

/**
 * Optimistic gate: a visitor without any session cookie goes straight to sign-in instead of seeing an empty console.
 * The control plane still validates the session on every API call.
 */
export function proxy(request: NextRequest) {
  if (isOpenPath(request.nextUrl.pathname, open)) return NextResponse.next()
  if (hasSession(request)) return passOn(request)
  return isDocumentNavigation(request.method, request.headers) ? toSignIn(request) : refuse()
}

export const config = {
  // /api/ is left out here, not in the list: Next buffers, and cuts off, the body of a request its proxy sees.
  matcher: ["/((?!api/|_next/).*)"],
}
