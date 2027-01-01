import { NextResponse, type NextRequest } from "next/server"
import { isDocumentNavigation } from "@/lib/auth-gate"
import { consoleOrigin, sessionCookieNames } from "@/lib/server/control-plane"

/**
 * Optimistic gate: a visitor without any session cookie goes straight to sign-in instead of
 * seeing an empty console (a shared recording's page, /r/, asks only when its share does). The control plane still validates the session on every API call.
 */
export function proxy(request: NextRequest) {
  if (sessionCookieNames.some((name) => request.cookies.has(name))) {
    // The page's path, for sending an ended session back here after sign-in (WithSession).
    const headers = new Headers(request.headers)
    headers.set("x-pb-path", request.nextUrl.pathname + request.nextUrl.search)
    return NextResponse.next({ request: { headers } })
  }
  // An RSC fetch, prefetch or server action without a session starts no sign-in: a plain
  // 401 makes the router fall back to a full page load, which then redirects once.
  if (!isDocumentNavigation(request.method, request.headers)) {
    return new NextResponse(null, { status: 401, headers: { "cache-control": "no-store" } })
  }
  const signIn = new URL("/auth/sign-in", consoleOrigin())
  const { pathname, search } = request.nextUrl
  if (pathname !== "/") signIn.searchParams.set("return_to", pathname + search)
  return NextResponse.redirect(signIn)
}

export const config = {
  matcher: [
    "/((?!api/|auth/|r/|login|setup$|link$|_next/|terminal/|environment-vault/|icon.svg|runtime-config.js|third-party-notices.txt).*)",
  ],
}
