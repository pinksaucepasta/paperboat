import { NextResponse, type NextRequest } from "next/server"
import { headersWithPath, isOpenPath, signInUrl } from "@/lib/gate"
import { publicConfig } from "@/lib/runtime-config"

/** Reached without a session. */
const open = [
  // The API checks the session itself.
  "/api/*",
  // Sign-in and one-time admin links.
  "/login*",
  "/link",
  // The way back from GitHub: a browser sends the strict session cookie only with what that page then asks.
  "/settings/github",
  // Files the signed-out pages load.
  "/icon.svg",
  "/runtime-config.js",
  "/third-party-notices.txt",
]

/** The browser sends its error events to the tracker named by this installation's DSN, so the policy is built per request. */
function contentSecurityPolicy(pathname: string) {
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
    // This page alone sends a form to GitHub, whose address the server gives (components/settings/github-app.tsx).
    pathname === "/settings/github" ? "form-action https:" : "form-action 'self'",
  ].join("; ")
}

const isSignedIn = (request: NextRequest) => request.cookies.has("pb-operator-session")

// The page's address is for what the server reads ahead (lib/server/operator.ts).
const passOn = (request: NextRequest) =>
  NextResponse.next({ request: { headers: headersWithPath(request.headers, request.nextUrl) } })

const toSignIn = (request: NextRequest) =>
  NextResponse.redirect(signInUrl("/login", process.env.ADMIN_ORIGIN ?? request.url, request.nextUrl))

/**
 * Optimistic gate: a visitor without the operator session cookie goes straight to sign-in. The control plane
 * still validates the session on every API call; this only saves an empty shell.
 */
export function proxy(request: NextRequest) {
  const { pathname } = request.nextUrl
  const allowed = isOpenPath(pathname, open) || isSignedIn(request)
  const response = allowed ? passOn(request) : toSignIn(request)
  response.headers.set("Content-Security-Policy", contentSecurityPolicy(pathname))
  return response
}

export const config = {
  matcher: ["/((?!_next/).*)"],
}
