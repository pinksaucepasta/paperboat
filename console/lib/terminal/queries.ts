"use client"

import { queryOptions } from "@tanstack/react-query"
import { traceFrom } from "@/lib/error-reference"
import { api, apiAction, ApiError, checked, idempotencyKey, retryAfterMs, send, type Data } from "@/lib/api"
import { queryKeys } from "@/lib/query-keys"
import type { TerminalSession } from "@/lib/terminal/use-terminal-connection"

export type AccessPolicy = Data<"/v1/terminal-sessions/{session_id}/browser-access-policy">
export type CodeAccess = Data<"/v1/terminal-sessions/{session_id}/code-access">
export type Participant = TerminalSession["participants"][number]

const sessionPath = (id: string) => `terminal-sessions/${encodeURIComponent(id)}`
const json = (method: string, body: unknown): RequestInit => ({
  method,
  headers: { "content-type": "application/json" },
  body: JSON.stringify(body),
})

export const terminalKeys = {
  list: ["terminal-sessions"] as const,
  session: (id: string) => ["terminal-sessions", id] as const,
  policy: (id: string) => ["terminal-sessions", id, "policy"] as const,
  code: (id: string) => ["terminal-sessions", id, "code-access"] as const,
}

/** A page of a workspace's terminals (Personal: on your own machines), newest activity first. */
export const terminalPageSize = 50

type TerminalPage = Data<"/v1/terminal-sessions">

function terminalsPath(params: Record<string, string>) {
  return `terminal-sessions?${new URLSearchParams(params)}`
}

/**
 * One page from the server, which searches (`q`), splits open from closed and counts (`total`).
 * `machine` narrows it to one machine's terminals.
 */
export const terminalsPageQuery = (options: { workspace: string; closed: boolean; q: string; page: number; machine?: string }) =>
  queryOptions({
    queryKey: queryKeys.terminalPage(options),
    queryFn: async ({ signal }) => {
      const page = await api<TerminalPage>(
        terminalsPath({
          workspace: options.workspace,
          limit: String(terminalPageSize),
          offset: String((options.page - 1) * terminalPageSize),
          closed: String(options.closed),
          ...(options.q && { q: options.q }),
          ...(options.machine && { machine_id: options.machine }),
        }),
        { signal },
      )
      return { items: page.sessions, total: page.pagination.total }
    },
    // Keep the last page while paging or searching, never across Open/Closed or to another machine
    // or workspace: those rows don't belong there.
    placeholderData: (previous, previousQuery) => {
      const before = previousQuery?.queryKey.at(-1) as typeof options | undefined
      return before?.workspace === options.workspace &&
        before.closed === options.closed &&
        before.machine === options.machine
        ? previous
        : undefined
    },
    refetchInterval: 15_000,
  })

/** How many open, or closed, terminals a workspace has, from the server's total. */
export const terminalTotalQuery = (workspace: string, closed: boolean, machine?: string) =>
  queryOptions({
    queryKey: [...terminalKeys.list, "total", workspace, closed, machine ?? ""] as readonly unknown[],
    queryFn: async ({ signal }) =>
      (
        await api<TerminalPage>(
          terminalsPath({ workspace, limit: "1", closed: String(closed), live: "false", ...(machine && { machine_id: machine }) }),
          { signal },
        )
      ).pagination.total,
    refetchInterval: 30_000,
  })

/**
 * One terminal with its live participants. Newer hosts push who is attached on the terminal's own
 * stream, and then this is only a safety net (`pushed`, 60 s); older hosts don't, so the page polls every 4 s.
 */
export const participantsPollMs = (pushed: boolean) => (pushed ? 60_000 : 4_000)

export const terminalQuery = (id: string, pushed = false) =>
  queryOptions({
    queryKey: terminalKeys.session(id),
    queryFn: ({ signal }) => api<TerminalSession>(`${sessionPath(id)}/sharing`, { signal }),
    refetchInterval: participantsPollMs(pushed),
  })

/** Owner only: who may open this terminal in a browser. */
export const policyQuery = (id: string) =>
  queryOptions({
    queryKey: terminalKeys.policy(id),
    queryFn: ({ signal }) => api<AccessPolicy>(`${sessionPath(id)}/browser-access-policy`, { signal }),
  })

/** Owner only: the join code for people without an account. */
export const codeAccessQuery = (id: string) =>
  queryOptions({
    queryKey: terminalKeys.code(id),
    queryFn: ({ signal }) => api<CodeAccess>(`${sessionPath(id)}/code-access`, { signal }),
  })

export function savePolicy(
  id: string,
  policy: AccessPolicy,
  next: { audience: AccessPolicy["audience"]; teamId?: string; emails: string[]; interactive: string[] },
) {
  return api<AccessPolicy>(
    `${sessionPath(id)}/browser-access-policy`,
    json("PUT", {
      expected_generation: policy.generation,
      audience: next.audience,
      team_id: next.audience === "team" ? next.teamId : "",
      allowed_emails: next.audience === "specific_emails" ? next.emails : [],
      interactive_emails: next.audience === "specific_emails" ? next.interactive : [],
      // The server requires an explicit yes before anyone outside the owner can run commands.
      confirm_interactive_access: next.audience === "specific_emails" && next.interactive.length > 0,
    }),
  )
}

export function changeCodeAccess(
  id: string,
  current: CodeAccess,
  change: {
    enabled: boolean
    reset?: boolean
    role: CodeAccess["role"]
    expiresIn: 3600 | 28800 | 86400
    confirmControl?: boolean
  },
) {
  return api<CodeAccess>(
    `${sessionPath(id)}/code-access`,
    json("PUT", {
      expected_generation: current.generation,
      enabled: change.enabled,
      reset: change.reset ?? false,
      role: change.role,
      expires_in_seconds: change.expiresIn,
      confirm_interactive_access: change.role === "interactive" && !!change.confirmControl,
    }),
  )
}

/** Owner only: disconnect someone and keep them out, whatever audience they came in through. */
export function removeParticipant(session: TerminalSession, accountId: string) {
  return api<TerminalSession>(
    `${sessionPath(session.id)}/participants/${encodeURIComponent(accountId)}/remove`,
    json("POST", { operation_id: idempotencyKey(), expected_generation: session.sharing.generation }),
  )
}

export type StartedShell = Data<"/v1/machines/{machine_id}/terminal-sessions", "post">

/** Starts a shell on a machine in a workspace and returns its id. A repeated `key` is the same shell. */
export const startShell = (machineId: string, workspace: string, key = idempotencyKey()) =>
  api<StartedShell>(`machines/${encodeURIComponent(machineId)}/terminal-sessions?workspace=${encodeURIComponent(workspace)}`, {
    method: "POST",
    headers: { "content-type": "application/json", "idempotency-key": key },
    body: JSON.stringify({}),
  })

/**
 * A shell of your own as the terminal page needs it before the server has described it: `shell` is missing while it is
 * being started, and `/sharing` replaces all of this a moment later.
 */
export const startingSession = (machine: { id: string; name: string }, shell?: StartedShell): TerminalSession => ({
  id: shell?.id ?? "",
  name: shell?.name ?? "New terminal",
  title: "",
  machine: machine.id,
  started_in: shell?.started_in ?? "",
  state: "running",
  desired_state: "open",
  runtime_state: "running",
  owner_account: "",
  can_manage: true,
  role: "owner",
  browser_only: false,
  target: { kind: "machine", id: machine.id, name: machine.name, machine_id: machine.id, machine_generation: 1, status: "ready", reason: "" },
  sharing: { generation: 0, team_id: "", audience: "none", grants: [], recent_output_warning: "" },
  participants: [],
  participants_available: false,
})

/** Ends the shell on the machine for everyone. The server may queue it (202) until the machine confirms. */
export function closeTerminal(machineId: string, sessionId: string) {
  return apiAction(
    `machines/${encodeURIComponent(machineId)}/terminal-sessions/${encodeURIComponent(sessionId)}/close`,
    { method: "POST" },
  )
}

/**
 * For people joining with a code: like `api`, but a 401 is an answer ("no access yet"), not a
 * reason to send them to sign-in, since they have no account.
 */
export async function guestApi<T>(path: string, init?: RequestInit): Promise<T> {
  const response = await send(`/api/v1/${path}`, {
    ...init,
    cache: "no-store",
    headers: { accept: "application/json", ...init?.headers },
  })
  const body = (await response.json().catch(() => null)) as {
    data?: T
    error?: { code?: string; message?: string; support_reference?: string; request_id?: string }
  } | null
  if (!response.ok || !body || body.data === undefined) {
    throw new ApiError(
      response.status,
      body?.error?.code ?? "unavailable",
      body?.error?.message ?? "Paperboat is temporarily unavailable.",
      undefined,
      retryAfterMs(response),
      traceFrom(response, body?.error),
    )
  }
  return checked(init?.method, path, body.data, response)
}

export type BrowserSession = { session: TerminalSession; access_method: "account" | "code" }

/** Who you are to this terminal: an account with access, or a guest admitted by code. */
export const browserSessionQuery = (id: string) =>
  queryOptions({
    queryKey: ["terminal-sessions", id, "browser-session"] as const,
    queryFn: ({ signal }) => guestApi<BrowserSession>(`${sessionPath(id)}/browser-session`, { signal }),
    retry: false,
  })
