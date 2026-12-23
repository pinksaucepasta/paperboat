"use client"

import { queryOptions } from "@tanstack/react-query"
import { api, idempotencyKey, type Schemas } from "@/lib/api"

export type Shell = "posix" | "powershell"

export type EnrollmentState =
  | "awaiting_bootstrap"
  | "awaiting_approval"
  | "approved"
  | "material_issued"
  | "installing"
  | "connecting"
  | "ready"
  | "cancelled"
  | "expired"
  | "denied"
  | "failed_retryable"
  | "revoked"
  | "disconnected"
  | "deleted"
  | "auth_consumed"

/** `failure_code`: why pairing was refused, for failed_retryable (e.g. machine_limit_reached). */
export type Enrollment = Omit<Schemas["MachineEnrollment"], "state"> & { state: EnrollmentState }

type EnrollmentStart = Enrollment & Pick<Schemas["MachineEnrollmentStart"], "bootstrap_token" | "bootstrap_command" | "server_url">

/** States after which the enrollment will not progress on its own. */
export const finishedStates = new Set<EnrollmentState>([
  "ready",
  "cancelled",
  "expired",
  "denied",
  "failed_retryable",
  "revoked",
  "deleted",
])

// Mirrors `machinealias.Valid` in paperboat-server/internal/machinealias/alias.go.
const reservedNames = new Set(
  "api auth bugreport config connect doctor e2ee exec inbox internal login logout machine pb ping preview serve session sessions ssh status transfer wait www".split(
    " ",
  ),
)

const transliterations: Record<string, string> = { ß: "ss", æ: "ae", œ: "oe", ø: "o", ł: "l", đ: "d", ð: "d", þ: "th", ı: "i" }

/** Sanitizes like the server (shared/machinename.Sanitize): lowercase, accents dropped, apostrophes
 * dropped, other runs of characters become one dash ("Zoë's Mac" → "zoes-mac"). */
export function normalizeName(value: string): string {
  return value
    .normalize("NFKD")
    .toLowerCase()
    .replace(/[\u0300-\u036f'’`ʼ]/g, "")
    .replace(/[ßæœøłđðþı]/g, (c) => transliterations[c] ?? "")
    .replace(/\p{L}/gu, (c) => (/[a-z]/.test(c) ? c : ""))
    .replace(/[^a-z0-9]+/g, "-")
    .replace(/^-+/, "")
    .slice(0, 63)
}

export function nameProblem(name: string): string | undefined {
  const value = name.replace(/-+$/, "")
  if (!value) return
  if (reservedNames.has(value)) return `“${value}” is reserved`
}

/** The error for a name another machine in the selected workspace already uses (trimmed, case-insensitive). */
export function nameTakenProblem(
  name: string,
  machines: readonly { alias?: string | null }[] | undefined,
  workspaceLabel: string,
): string | undefined {
  const value = name.trim().replace(/-+$/, "").toLowerCase()
  if (!value || !machines) return
  if (!machines.some((machine) => machine.alias?.trim().toLowerCase() === value)) return
  return `A machine named ${value} already exists in ${workspaceLabel}. Choose another name.`
}

/** The server publishes `curl -fsSL <installer> | sh`; the installer address is the part to reuse. */
export function installUrlFrom(bootstrapCommand: string | undefined): string | undefined {
  return bootstrapCommand?.match(/https:\/\/[^\s'"|]+/)?.[0]
}

/** The version the server runs, which a new computer installs; absent on a test build. */
export const serverVersionQuery = queryOptions({
  queryKey: ["server-version"],
  queryFn: ({ signal }) => api<{ server_version?: string }>("client/update-policy", { signal }),
  staleTime: 5 * 60_000,
})

/** `PB_VERSION` for an install line. Anything but a release version is left out: the value goes into a shell line. */
export const versionVariables = (version: string | undefined): [string, string][] =>
  version && /^\d{4}\.\d{2}\.\d{2}\.\d+$/.test(version) ? [["PB_VERSION", version]] : []

/**
 * One address for both shells (it serves install.sh to curl and install.ps1 to PowerShell). The same token goes to
 * either one in the installer's environment, never in a URL: `PB_TOKEN` and, for a chosen name, `PB_NAME`.
 * `PB_VERSION` is the server's version, so a new computer starts on it.
 */
export function installCommand(installUrl: string, shell: Shell, token?: string, name?: string, version?: string): string {
  const variables = [
    ...versionVariables(version),
    ...(token ? [["PB_TOKEN", token], ...(name ? [["PB_NAME", name]] : [])] : []),
  ]
  return shell === "posix"
    ? `curl -fsSL ${installUrl} | ${variables.map(([key, value]) => `${key}='${value}' `).join("")}sh`
    : `${variables.map(([key, value]) => `$env:${key}='${value}'; `).join("")}irm ${installUrl} | iex`
}

/** `workspace` is "personal" (the default) or the team the machine joins when it pairs. */
export async function startEnrollment({ workspace }: { workspace: string }): Promise<EnrollmentStart> {
  return api<EnrollmentStart>("machine-enrollments", {
    method: "POST",
    headers: { "content-type": "application/json", "idempotency-key": idempotencyKey() },
    body: JSON.stringify(workspace === "personal" ? {} : { workspace }),
  })
}

export function cancelEnrollment(id: string): Promise<unknown> {
  return api(`machine-enrollments/${encodeURIComponent(id)}/cancel`, { method: "POST" })
}

export const enrollmentQuery = (id: string) =>
  queryOptions({
    queryKey: ["enrollments", id],
    queryFn: ({ signal }) => api<Enrollment>(`machine-enrollments/${encodeURIComponent(id)}`, { signal }),
    refetchInterval: (query) => (query.state.data && finishedStates.has(query.state.data.state) ? false : 2000),
  })
