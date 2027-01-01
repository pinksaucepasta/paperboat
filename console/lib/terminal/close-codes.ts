import { ApiError } from "@/lib/api"
import type { TerminalPhase } from "@/lib/terminal/use-terminal-connection"

/**
 * Why a browser terminal stopped, and what the page does about it, keyed by the `code` of the
 * WASM worker's close-state event (cli/internal/browserterminal). The worker maps the socket's
 * close reason, then its close number, to one of these; anything unknown is `protocol`. The raw
 * close number is for diagnostics only and is never branched on.
 *
 * `reconnect`: the controller retries on its own. `silent`: it does so with no error shown. `immediate`: it
 * retries at once instead of after the backoff.
 */
export type CloseCode =
  | "no_access"
  | "access_ended"
  | "ended"
  | "revoked"
  | "expired"
  | "limit"
  | "too_many_pending"
  | "machine_unavailable"
  | "edge_unavailable"
  | "terminal_service_unavailable"
  | "moved"
  | "stalled"
  | "protocol"

export type CloseOutcome = {
  phase: TerminalPhase | "reconnect"
  message: string
  silent?: boolean
  immediate?: boolean
}

export const terminalCloseCodes: Readonly<Record<CloseCode, CloseOutcome>> = {
  no_access: { phase: "denied", message: "You do not have access to this terminal. Ask its owner." },
  access_ended: {
    phase: "denied",
    message: "This terminal has closed or is no longer shared with you. Ask its owner.",
  },
  // Revoked only says the access policy changed: a fresh ticket says whether this person is still allowed
  // (the owner always is), so the page asks instead of showing "removed".
  revoked: { phase: "reconnect", message: "", silent: true },
  ended: { phase: "closed", message: "This terminal has ended." },
  expired: { phase: "reconnect", message: "", silent: true },
  limit: { phase: "limit", message: "The browser terminal limit is reached. Close one." },
  too_many_pending: { phase: "reconnect", message: "Too many terminals are opening at once. Retrying shortly." },
  machine_unavailable: {
    phase: "reconnect",
    message: "The machine is unavailable right now. This resumes when it is back.",
  },
  edge_unavailable: { phase: "reconnect", message: "The connection was interrupted." },
  terminal_service_unavailable: {
    phase: "reconnect",
    message: "The machine’s terminal service is not responding. This resumes when it answers.",
  },
  // 4301: pb update replaced the machine's generation this connection ran on and that one stopped serving it;
  // the new one serves already, so reattach at once (sequence replay keeps the screen).
  moved: { phase: "reconnect", message: "", silent: true, immediate: true },
  // The machine sent nothing, not even its 5 s heartbeat, for 10 s (shared/terminalprotocol StallAfter, as pb connect):
  // the socket is black-holed, so the page says so and replaces it after the first backoff step (the reason stays
  // readable meanwhile; the 10 s were the wait already).
  stalled: { phase: "reconnect", message: "The machine stopped answering for 10 seconds." },
  protocol: { phase: "transport-error", message: "The machine sent something this page could not use. You can retry." },
}

/**
 * The wait before reconnecting after outcome: undefined means the backoff decides. An immediate outcome
 * reconnects at once only for the first such close since the last attach (`immediateSpent` false); a
 * generation that keeps answering it would otherwise loop with no bound.
 */
export function reconnectWait(outcome: CloseOutcome, immediateSpent: boolean): number | undefined {
  return outcome.immediate && !immediateSpent ? 0 : undefined
}

/** The words for an ended terminal, with the process's exit status when the machine sent one ("exited 143 (SIGTERM)"). */
export function endedMessage(outcome: CloseOutcome, exitStatus?: string): string {
  return outcome.phase === "closed" && exitStatus ? `This terminal has ended: ${exitStatus}.` : outcome.message
}

function isCloseCode(code: string | undefined): code is CloseCode {
  return !!code && Object.hasOwn(terminalCloseCodes, code)
}

/**
 * Failures inside the encrypted channel (the machine's attach and stream errors, not socket
 * closes) carry the host protocol's codes; each names one of the table's codes.
 */
const workerCodes: Readonly<Record<string, CloseCode>> = {
  connection_failed: "edge_unavailable",
  connection_lost: "edge_unavailable",
  output_key_lag: "edge_unavailable",
  replay_gap: "edge_unavailable",
  connection_stalled: "stalled",
  credential_expired: "expired",
  not_found_or_forbidden: "no_access",
  stale_generation: "revoked",
  machine_identity_unverified: "no_access",
  terminal_closed: "ended",
  closed: "ended",
}

/** The code of a worker `state` event: a socket close's code, else the in-channel code's. */
export function workerCloseCode(event: { state?: string; code?: string }): CloseCode | null {
  if (isCloseCode(event.code)) return event.code
  if (event.code && Object.hasOwn(workerCodes, event.code)) return workerCodes[event.code]
  if (event.state === "closed") return "ended"
  if (event.state === "denied") return "no_access"
  if (event.state === "transport-error") return "protocol"
  return null
}

/** Ticket API refusals, by the server's error code first and its status second. */
const ticketCodes: Readonly<Record<string, CloseCode>> = {
  machine_edge_unavailable: "machine_unavailable",
  terminal_session_closed: "ended",
  too_many_pending_tickets: "too_many_pending",
  browser_terminal_limit_reached: "limit",
}

/**
 * The code of a failed ticket request; null when it was not an API refusal. `revoked`: it follows a close that took this
 * person's access away.
 */
export function ticketCloseCode(reason: unknown, revoked = false): CloseCode | null {
  if (!(reason instanceof ApiError)) return null
  if (Object.hasOwn(ticketCodes, reason.code)) return ticketCodes[reason.code]
  if (reason.status === 401 || reason.status === 403) return "no_access"
  // A missing terminal has ended; it is not an access problem. Right after access was taken away it is one: the server
  // answers the same for a terminal this person may not see.
  if (reason.status === 404) return revoked ? "access_ended" : "ended"
  if (reason.status === 429) return "too_many_pending"
  return "edge_unavailable"
}

/**
 * The wait before the next automatic reconnect: every second for the first minute of an outage, since brief cuts heal
 * in seconds, then every 2 s.
 */
export function nextReconnectDelay(previousMs: number, outageMs: number): number {
  if (outageMs < 60_000) return 1000
  return 2000
}
