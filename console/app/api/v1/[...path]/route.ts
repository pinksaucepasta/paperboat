import {
  consoleOrigin,
  controlPlaneFetch,
  csrfCredentials,
  isSameOrigin,
  RefusedByMaintenance,
  relayCookies,
} from "@/lib/server/control-plane"
import { maintenanceFrom } from "@/lib/maintenance"
import { consoleClientIpHeaders } from "@/lib/client-ip"
import { withDeadline } from "@/lib/deadline"
import { outageOver, reportOutage } from "@/lib/outage-report"
import { logFailureLine } from "@/lib/log-line"

/**
 * Same-origin relay to the control plane. The control plane authenticates and authorizes
 * every call from the forwarded session cookie; this route adds only origin enforcement and
 * the CSRF header, so browser code never handles either credential.
 */
type Context = { params: Promise<{ path: string[] }> }

const segment = /^[A-Za-z0-9_.:@~-]{1,256}$/
/**
 * Joining a terminal with a code, opening a shared recording and a team's setup link may have no account behind them:
 * the control plane authenticates these writes by the console origin and the terminal's own guest cookie, the share or
 * the link's cookie, not a session or CSRF token. Only these exact routes skip the session-backed CSRF step.
 */
const guestWrites =
  /^(terminal-sessions\/[A-Za-z0-9_-]{1,128}\/(code-join|guest-browser-ticket)|recording-shares\/[A-Za-z0-9_-]{1,64}\/open|setup-link(\/.+)?)$/
/**
 * Signing in to a server with its own accounts, or at a team's company: these writes may come before there is a session, so they pass without a
 * CSRF token when there is none. The control plane checks the console origin, and counts tries per visitor address.
 */
const signInWrites =
  /^auth\/(password\/(sign-in|sign-up|forgot)|passkeys\/sign-in(\/start)?|links\/(inspect|use)|second-factor\/(verify|setup|setup\/confirm)|(providers|teams)\/[A-Za-z0-9_-]{1,128}\/(start|callback))$/
const forwardedRequestHeaders = [
  "accept",
  "content-type",
  "idempotency-key",
  "if-match",
  "last-event-id",
  "paperboat-user-code",
]
const forwardedResponseHeaders = [
  "support-reference",
  "request-id",
  "content-type",
  "cache-control",
  "etag",
  "retry-after",
  "content-disposition",
  "content-length",
]

/** The route without ids: only word segments (`terminal-sessions`) are kept, so a log line never holds a token or id. */
const routeOf = (path: string[]) => path.map((part) => (/^[a-z]+(-[a-z]+)*$/.test(part) ? part : ":id")).join("/")

/**
 * One reference per request: sent to the control plane (which records its failures under it) and returned in the
 * Support-Reference header, so what the browser shows is what the control plane and this log hold. A 5xx or this
 * relay's own refusal is logged with it.
 */
function logFailure(reference: string, status: number, method: string, path: string[], requestId?: string | null) {
  if (status < 500 && status !== 403) return
  logFailureLine("console api failure", {
    support_reference: reference,
    request_id: requestId,
    status,
    method,
    route: routeOf(path),
  })
}

async function relay(request: Request, { params }: Context): Promise<Response> {
  const { path } = await params
  const reference = `support_${crypto.randomUUID()}`
  const refuse = (status: number, code: string, message: string) => {
    logFailure(reference, status, request.method, path)
    return problem(status, code, message, reference)
  }
  if (path.some((part) => !segment.test(part) || part === "." || part === "..")) {
    return problem(404, "not_found", "Not found.", reference)
  }
  const unsafe = !["GET", "HEAD"].includes(request.method)
  if (unsafe && !isSameOrigin(request)) {
    return refuse(403, "origin_failed", "Request origin is not allowed.")
  }

  const headers = new Headers({ "support-reference": reference })
  for (const name of forwardedRequestHeaders) {
    const value = request.headers.get(name)
    if (value) headers.set(name, value)
  }
  let cookie = request.headers.get("cookie") ?? ""
  let issued: Response | undefined
  const signingIn = unsafe && signInWrites.test(path.join("/"))
  // The server limits sign-in tries and applies its address rules by the visitor's address, not the console's.
  if (unsafe || path[0] === "auth")
    for (const [name, value] of Object.entries(consoleClientIpHeaders(request.headers))) headers.set(name, value)
  if (unsafe && guestWrites.test(path.join("/"))) {
    headers.set("origin", consoleOrigin())
  } else if (unsafe) {
    let csrf: Awaited<ReturnType<typeof csrfCredentials>>
    try {
      csrf = await csrfCredentials(cookie)
    } catch (error) {
      if (error instanceof RefusedByMaintenance) return answer(error.answer, reference)
      reportOutage("relay-csrf", error, reference)
      return refuse(503, "unavailable", "Paperboat is temporarily unavailable.")
    }
    outageOver("relay-csrf")
    if (!csrf && !signingIn) return problem(401, "unauthenticated", "Authentication is required.", reference)
    if (csrf) {
      cookie = csrf.cookie
      issued = csrf.issued
      headers.set("x-csrf-token", csrf.token)
    }
    headers.set("origin", consoleOrigin())
  }
  if (cookie) headers.set("cookie", cookie)

  const search = new URL(request.url).search
  let upstream: Response
  try {
    const route = path.join("/")
    // Event streams stay open; the browser's disconnect is their only deadline. Everything else is a small JSON body,
    // also ends when the browser goes away, and has the deadline.
    const open = request.headers.get("accept") === "text/event-stream"
    // Finishing a GitHub connect creates the config repository, many calls to GitHub: giving up at the ordinary
    // deadline loses the answer of a connect that succeeds. A little over the server's minute, so its answer arrives.
    const connecting = unsafe && route === "github/oauth/callback"
    // Sending an Inbox file to a phone: the machine copies the file before it answers (the server gives it 90 s).
    const copying = unsafe && /^machines\/[^/]+\/inbox\/[^/]+\/send$/.test(route)
    // Waiting for a machine to change (lib/presence-live.ts): the server answers within 25 s.
    const waiting = route === "machines/events"
    // Writing variables or a new key for them can be tens of megabytes: the server needs longer to check and store it.
    const storing =
      unsafe &&
      /^environment\/(scopes\/[^/]+\/[^/]+\/records|rotate-personal(\/[^/]+\/scopes)?|teams\/[^/]+\/rotate)$/.test(
        route,
      )
    const long = connecting || copying || waiting || storing
    upstream = await controlPlaneFetch(
      `/v1/${path.join("/")}${search}`,
      {
        method: request.method,
        headers,
        body: unsafe ? await request.arrayBuffer() : undefined,
        signal: long
          ? withDeadline(request.signal, copying || storing ? 100_000 : connecting ? 65_000 : 35_000)
          : request.signal,
      },
      { deadline: !open && !long },
    )
    // Read here, but for an event stream: a server that restarts mid-answer is the same outage as one that never
    // answers; passed on cut short, the page would report an answer it cannot read.
    if (!open && upstream.body) upstream = new Response(await upstream.arrayBuffer(), upstream)
  } catch (error) {
    // The browser going away (Next's ResponseAborted) is neither an outage nor a failure: nobody reads this answer.
    if (request.signal.aborted) return problem(503, "unavailable", "Paperboat is temporarily unavailable.", reference)
    logFailure(reference, 503, request.method, path)
    // The control plane cannot report its own absence; the reference ties this event to the log line and the page.
    reportOutage("relay-upstream", error, reference)
    logFailureLine("control plane unreachable", { support_reference: reference, cause: String(error) })
    return problem(503, "unavailable", "Paperboat is temporarily unavailable.", reference)
  }
  outageOver("relay-upstream")
  // Maintenance is switched on by us, not a failure.
  if (!(await maintenanceFrom(upstream)))
    logFailure(reference, upstream.status, request.method, path, upstream.headers.get("request-id"))

  const response = answer(upstream, reference)
  if (issued) relayCookies(issued, response)
  relayCookies(upstream, response)
  return response
}

/** The control plane's answer for the browser: its status, its body and the headers a page needs. */
function answer(upstream: Response, reference: string): Response {
  const responseHeaders = new Headers({ "cache-control": "no-store", "support-reference": reference })
  for (const name of forwardedResponseHeaders) {
    const value = upstream.headers.get(name)
    if (value) responseHeaders.set(name, value)
  }
  // fetch() hands over the decoded body; a compressed upstream's length would cut it short.
  if (upstream.headers.get("content-encoding")) responseHeaders.delete("content-length")
  return new Response(upstream.body, { status: upstream.status, headers: responseHeaders })
}

function problem(status: number, code: string, message: string, reference: string): Response {
  return Response.json(
    { error: { code, message, support_reference: reference } },
    { status, headers: { "cache-control": "no-store", "support-reference": reference } },
  )
}

export { relay as GET, relay as POST, relay as PUT, relay as PATCH, relay as DELETE }
