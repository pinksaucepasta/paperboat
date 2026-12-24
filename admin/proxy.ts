import { NextResponse, type NextRequest } from "next/server"
import { publicConfig } from "@/lib/runtime-config"

/** Reached without a session: the API (which checks it itself), sign-in and what the sign-in page loads. */
const open = /^\/(api\/|login|link$|icon\.svg|patterns\/|runtime-config\.js)/

/** The browser sends its error events to the tracker named by this installation's DSN, so the policy is built per request. */
function contentSecurityPolicy() {
  const dsn = publicConfig().sentryDsn
  return [
    "default-src 'self'",
    // Next injects inline bootstrap scripts and styles; nothing else may run, load or frame.
    "script-src 'self' 'unsafe-inline'" + (process.env.NODE_ENV === "production" ? "" : " 'unsafe-eval'"),
    "style-src 'self' 'unsafe-inline'",
    "img-src 'self' data:",
    "font-src 'self' data:",
    ["connect-src 'self'", dsn && new URL(dsn).origin].filter(Boolean).join(" "),
    "frame-ancestors 'none'",
    "base-uri 'none'",
    "form-action 'self'",
  ].join("; ")
}

/**
 * Optimistic gate: a visitor without the operator session cookie goes straight to sign-in. The control plane
 * still validates the session on every API call; this only saves an empty shell.
 */
export function proxy(request: NextRequest) {
  const { pathname, search } = request.nextUrl
  let response = NextResponse.next()
  if (!open.test(pathname) && !request.cookies.has("pb-operator-session")) {
    const signIn = new URL("/login", process.env.ADMIN_ORIGIN ?? request.url)
    if (pathname !== "/") signIn.searchParams.set("return_to", pathname + search)
    response = NextResponse.redirect(signIn)
  }
  response.headers.set("Content-Security-Policy", contentSecurityPolicy())
  return response
}

export const config = {
  matcher: ["/((?!_next/).*)"],
}
