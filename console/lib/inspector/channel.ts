"use client"

import { useCallback, useEffect, useRef, useState } from "react"
import { api, ApiError, type Data } from "@/lib/api"
import { connectConfig, verifyTicketKey } from "@/lib/terminal/browser-root-key"
import { validTicketSubprotocols } from "@/lib/terminal/browser-ticket"
import {
  loadBrowserTerminal,
  type BrowserTerminalAPI,
  type BrowserTerminalEvent,
} from "@/lib/terminal/browser-terminal-wasm"

/**
 * The console side of a tunnel's inspector. Captures stay on the machine: the
 * server only issues per-action grants and a single-use ticket for a machine-scoped E2E channel;
 * every capture read and write travels inside that channel to the daemon's inspector API.
 */

export type InspectorAction = "inspect" | "replay"

/** What one inspector shows: one route of a tunnel. */
export type InspectorScope = { resource: string; route: string }

/** Where the channel is. Everything other than `ready` is shown as a full-page state. */
export type ChannelPhase =
  | "connecting"
  | "ready"
  | "reconnecting"
  | "offline" // 409 machine_unavailable: retried with backoff
  | "denied" // no inspect right, or access ended mid-view: final
  | "update" // the machine's daemon lacks the inspector capability: final
  | "gone" // the tunnel no longer exists: final

export type DaemonReply = { status: number; body: unknown }

/** A daemon error (`{code}` envelope) or a channel failure, with a code callers can branch on. */
export class InspectorError extends Error {
  constructor(
    readonly status: number,
    readonly code: string,
    message: string,
  ) {
    super(message)
  }
}

/** Why a capture can't be replayed (inspector.IneligibleError), to go after "Can’t replay: ". */
export const replayReasons: Record<string, string> = {
  raw_disabled: "the machine didn’t keep the exact request. Turn on Bodies for the next ones.",
  raw_truncated: "its body was too large to keep. Send it again from the app it came from.",
  raw_too_large: "its body is too long to send. Send it again from the app it came from.",
  raw_missing: "the machine didn’t keep all of it. Send it again from the app it came from.",
  request_incomplete: "it never finished arriving. Send it again from the app it came from.",
  stream_unsupported: "WebSockets and gRPC can’t be repeated. Connect again from the app.",
  unsupported: "this method can’t be repeated. Send it again from the app it came from.",
}

/** What the machine's other refusals mean, by reason or code (inspectorapi.inspectorStatusLeaf). */
const refusals: Record<string, string> = {
  edit_path: "The path must start with / and stay on this address.",
  edit_path_outside: "That path belongs to another route of this tunnel.",
  edit_header: "A header is invalid or one Paperboat sets itself.",
  invalid_inspector_request: "The machine couldn’t read this. Reload the page, then try again.",
  inspector_audit_unavailable: "The machine can’t log replays right now, so nothing was sent. Try again in a moment.",
  inspector_authority_stale: "The machine’s clock is wrong. Set it to the right time, then try again.",
  inspector_busy: "The machine is busy with other requests. Try again in a moment.",
  inspector_expired: "The service isn’t being served right now. Try again when it’s back.",
  inspector_forbidden: "You can’t do this on this tunnel. Ask its owner for access.",
  inspector_generation_stale: "The route changed since this request was captured. Pick a newer one.",
  inspector_not_enabled: "Capture is off. Turn it on, then try again.",
  inspector_not_found: "The machine no longer keeps this request. Pick a newer one.",
  inspector_over_budget: "The machine has no room for more requests right now. Try again in a moment.",
  inspector_replay_ambiguous:
    "The service didn’t answer. It may have received the request, so check before sending it again.",
  inspector_replay_conflict: "This replay was mixed up with another one. Send it again.",
  inspector_replay_ineligible: "This request can’t be replayed. Send it again from the app it came from.",
  inspector_unauthorized: "Your access to this tunnel ended. Reload the page.",
  inspector_unavailable: "The machine couldn’t answer. Try again in a moment.",
}

/** A refusal in words; undefined for one this page doesn't know. */
export const refusalOf = (code: string, reason = ""): string | undefined =>
  replayReasons[reason] ? `Can’t replay: ${replayReasons[reason]}` : (refusals[reason] ?? refusals[code])

type Grant = Data<"/v1/inspector/credentials", "post">
type Grants = { inspect: Grant; replay?: Grant }

type Ticket = Data<"/v1/inspector/browser-ticket", "post">

const GRANT_TTL = 300
const json = (body: unknown): RequestInit => ({
  method: "POST",
  headers: { "content-type": "application/json" },
  body: JSON.stringify(body),
  cache: "no-store",
})
const BACKOFF = [1_000, 2_000, 4_000, 8_000, 15_000, 30_000]

async function issue(scope: InspectorScope, action: InspectorAction): Promise<Grant> {
  return api<Grant>(
    "inspector/credentials",
    json({
      resource_kind: "tunnel",
      resource_id: scope.resource,
      route_id: scope.route,
      action,
      ttl_seconds: GRANT_TTL,
    }),
  )
}

/** Extend a live grant in place; the credential and its token stay the same. */
async function renew(grant: Grant): Promise<Grant> {
  const next = await api<Data<"/v1/inspector/credentials/{credential_id}/renew", "post">>(
    `inspector/credentials/${encodeURIComponent(grant.credential_id)}/renew`,
    json({ ttl_seconds: GRANT_TTL }),
  )
  return { ...grant, expires_at: next.expires_at }
}

function revoke(grant: Grant | undefined) {
  if (!grant) return
  void api(`inspector/credentials/${encodeURIComponent(grant.credential_id)}`, {
    method: "DELETE",
    keepalive: true,
  }).catch(() => undefined)
}

/** Inspect is required; replay is optional (403 means this person may look but not replay). */
async function issueGrants(scope: InspectorScope): Promise<Grants> {
  const inspect = await issue(scope, "inspect")
  try {
    return { inspect, replay: await issue(scope, "replay") }
  } catch (error) {
    if (error instanceof ApiError && error.status === 403) return { inspect }
    revoke(inspect)
    throw error
  }
}

const inspectorOpenFailed = "Couldn’t open the inspector safely. Reload the page to try again."

function checkTicket(ticket: Ticket, machineId: string) {
  if (ticket.role !== "inspector")
    throw new Error(inspectorOpenFailed, { cause: "The inspector ticket has an invalid role." })
  if (ticket.machine_id !== machineId) throw new Error("The inspector ticket is for a different machine.")
  if (!validTicketSubprotocols(ticket.subprotocols))
    throw new Error(inspectorOpenFailed, { cause: "The encrypted inspector ticket is invalid." })
  const expiresAt = Date.parse(ticket.expires_at)
  if (!Number.isFinite(expiresAt) || expiresAt <= Date.now())
    throw new Error("The ticket expired before connecting. Retrying.")
  const url = new URL(ticket.stream_url)
  if (url.protocol !== "wss:" || url.username || url.password || url.hash)
    throw new Error(inspectorOpenFailed, { cause: "The inspector service did not provide a secure address." })
  return url
}

/** Final phases from a server or channel error code; undefined means retry. */
function finalPhase(error: unknown): ChannelPhase | undefined {
  const code = error instanceof ApiError || error instanceof InspectorError ? error.code : ""
  const status = error instanceof ApiError ? error.status : 0
  if (code === "capability_required") return "update"
  if (code === "machine_unavailable") return "offline"
  if (status === 404) return "gone"
  if (code === "inspector_not_authorized" || status === 401 || status === 403) return "denied"
  return undefined
}

/** Whether a failed read of the tunnel replaces its page: a passing failure leaves what is open alone. */
export function pageFailure({ error, data }: { error: unknown; data?: unknown }): "gone" | "unread" | null {
  if (error instanceof ApiError && error.status === 404) return "gone"
  return error && !data ? "unread" : null
}

/**
 * `stillRouting` re-reads the tunnel: the server refuses inspection while it does not route, and that is no
 * lost right. One scope per mounted hook: a page that shows another route remounts it.
 */
export function useInspectorChannel(
  { resource, route }: InspectorScope,
  machineId: string,
  stillRouting: () => Promise<boolean>,
) {
  const [phase, setPhase] = useState<ChannelPhase>("connecting")
  const [message, setMessage] = useState("")
  const [canReplay, setCanReplay] = useState(false)
  const grants = useRef<Grants | null>(null)
  const browser = useRef<BrowserTerminalAPI | null>(null)
  const connection = useRef("")
  const attempt = useRef(0)
  const timer = useRef<number | undefined>(undefined)
  const disposed = useRef(false)
  const startRef = useRef<() => void>(() => undefined)
  const stillRoutingRef = useRef(stillRouting)
  useEffect(() => {
    stillRoutingRef.current = stillRouting
  }, [stillRouting])

  const retry = useCallback((reason: string, next: ChannelPhase = "reconnecting") => {
    if (disposed.current) return
    setPhase(next)
    setMessage(reason)
    window.clearTimeout(timer.current)
    const delay = BACKOFF[Math.min(attempt.current, BACKOFF.length - 1)]
    attempt.current++
    timer.current = window.setTimeout(() => startRef.current(), delay)
  }, [])

  const onEvent = useCallback(
    (id: string, event: BrowserTerminalEvent) => {
      if (disposed.current || event.type !== "state" || (connection.current && id && connection.current !== id)) return
      if (event.state === "connected") {
        attempt.current = 0
        setPhase("ready")
        setMessage("")
        return
      }
      if (event.state === "denied") {
        connection.current = ""
        // The edge ends a channel with "revoked" when a grant it admitted is replaced, and this page swaps its
        // grants while open. That is not a lost right: reconnect, and the fresh ticket decides.
        if (event.code === "revoked") return retry("Reconnecting with refreshed access…")
        if (event.code === "capability_required") {
          setPhase("update")
          setMessage(event.message ?? "")
          return
        }
        void stillRoutingRef.current().then((routing) => {
          if (disposed.current) return
          if (!routing) return retry("Waiting for it to route…")
          setPhase("denied")
          setMessage(event.message ?? "")
        })
        return
      }
      if (["reconnecting", "closed", "transport-error"].includes(event.state ?? "")) {
        connection.current = ""
        // A machine running an older Paperboat refuses the inspector channel
        // before it opens, which looks like a transport error every time.
        retry(
          attempt.current >= 2
            ? "Still cannot open the encrypted channel. If this continues, update Paperboat on the machine (pb update)."
            : "The connection to the machine was lost. Reconnecting…",
        )
      }
    },
    [retry],
  )

  const start = useCallback(async () => {
    if (disposed.current) return
    let identityID = ""
    // Grants issued before a policy save are fenced by it; only a refusal of
    // freshly issued grants means access really ended.
    const fresh = grants.current === null
    try {
      const runtime = (browser.current ??= await loadBrowserTerminal())
      grants.current ??= await issueGrants({ resource, route })
      setCanReplay(Boolean(grants.current.replay))
      const identity = await runtime.createIdentity()
      if ("error" in identity) throw new Error(identity.message)
      identityID = identity.id
      const ticket = await api<Ticket>(
        "inspector/browser-ticket",
        json({
          credential_id: grants.current.inspect.credential_id,
          browser_public_key_sha256: identity.public_key_sha256,
        }),
      )
      const url = checkTicket(ticket, machineId)
      const pin = await verifyTicketKey(
        runtime,
        ticket.owner_account_id,
        ticket.root_public_key,
        ticket.root_fingerprint,
        ticket.root_key_id,
      )
      if (disposed.current) return
      let started = ""
      const result = await runtime.connect(
        identity.id,
        connectConfig(url.href, ticket.subprotocols, machineId, pin, { mode: "inspector" }),
        (event) => onEvent(started, event),
      )
      identityID = ""
      if (!result.id) throw new InspectorError(0, result.error ?? "connection_failed", result.message ?? "")
      started = result.id
      if (disposed.current) return runtime.leave(started)
      connection.current = started
    } catch (error) {
      if (identityID) browser.current?.discardIdentity(identityID)
      if (disposed.current) return
      const final = finalPhase(error)
      const text = error instanceof Error ? error.message : "The inspector could not connect."
      const routing = final !== "denied" || (await stillRoutingRef.current())
      if (disposed.current) return
      if (!routing) {
        // The machine is restarting or the tunnel starts: wait for it.
        retry("Waiting for it to route…")
      } else if (final === "denied" && !fresh && grants.current) {
        revoke(grants.current.inspect)
        revoke(grants.current.replay)
        grants.current = null
        retry("Access changed. Reconnecting with fresh permissions…")
      } else if (final === "offline") retry(text, "offline")
      else if (final) {
        setPhase(final)
        setMessage(text)
      } else retry(text)
    }
  }, [machineId, onEvent, resource, retry, route])

  useEffect(() => {
    startRef.current = () => void start()
  }, [start])

  useEffect(() => {
    disposed.current = false
    // Out of the render pass: the first connect sets state.
    timer.current = window.setTimeout(() => startRef.current(), 0)
    return () => {
      disposed.current = true
      window.clearTimeout(timer.current)
      if (connection.current) browser.current?.leave(connection.current)
      connection.current = ""
      revoke(grants.current?.inspect)
      revoke(grants.current?.replay)
      grants.current = null
    }
  }, [])

  /** One daemon inspector API call over the E2E channel, with the grant for `action`. */
  /**
   * The machine refused a grant: revoked, or fenced by a policy save.
   * Reconnect with fresh grants; if access really ended, the server refuses
   * them and the page says so.
   */
  const refreshAccess = useCallback(() => {
    if (connection.current) browser.current?.leave(connection.current)
    connection.current = ""
    revoke(grants.current?.inspect)
    revoke(grants.current?.replay)
    grants.current = null
    retry("Access changed. Reconnecting with fresh permissions…")
  }, [retry])

  // A grant is extended in place a minute before it ends (same credential, so the open channel is never closed for it).
  // A credential that no longer renews (revoked, or its access changed) reconnects with fresh grants; a refusal there is final.
  useEffect(() => {
    const refresh = window.setInterval(async () => {
      const current = grants.current
      if (!current || Date.parse(current.inspect.expires_at) - Date.now() > 60_000) return
      try {
        const next: Grants = {
          inspect: await renew(current.inspect),
          replay: current.replay && (await renew(current.replay)),
        }
        if (!disposed.current && grants.current === current) {
          grants.current = next
          setCanReplay(Boolean(next.replay))
        }
      } catch (error) {
        const final = finalPhase(error)
        // A tunnel that is not routing refuses grants for now; the next start retries.
        if (final === "denied") {
          if (await stillRoutingRef.current()) refreshAccess()
        } else if (final && final !== "offline") {
          setPhase(final)
          setMessage(error instanceof Error ? error.message : "")
        }
      }
    }, 15_000)
    return () => window.clearInterval(refresh)
  }, [refreshAccess])

  const request = useCallback(
    async (action: InspectorAction, method: string, path: string, query?: Record<string, string>, body?: unknown) => {
      const grant = grants.current?.[action]
      const id = connection.current
      if (!grant || !id || !browser.current)
        throw new InspectorError(0, "not_connected", "Not connected to the machine.")
      const payload: Record<string, unknown> = { grant: grant.token, method, path }
      if (query) payload.query = query
      if (body !== undefined) payload.body = body
      const reply = await browser.current.inspectorRequest(id, payload)
      if (reply.error) {
        // The machine re-checks every grant live; a refusal means access ended.
        if (reply.error === "not_found_or_forbidden") refreshAccess()
        throw new InspectorError(0, reply.error, reply.message ?? "The machine did not answer.")
      }
      const result = reply.result as DaemonReply
      if (result.status >= 400) {
        const { code = "inspector_unavailable", reason = "" } =
          (result.body as { code?: string; reason?: string } | null) ?? {}
        // The daemon re-checks the grant live: losing the right ends the view.
        if (code === "inspector_forbidden" || code === "inspector_unauthorized") refreshAccess()
        throw new InspectorError(result.status, code, refusalOf(code, reason) ?? refusals.inspector_unavailable)
      }
      return result.body
    },
    [refreshAccess],
  )

  return { phase, message, canReplay, request }
}
