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

type EnrollmentStart = Enrollment &
  Pick<Schemas["MachineEnrollmentStart"], "bootstrap_token" | "bootstrap_command" | "server_url">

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
  "api auth bugreport config connect doctor e2ee exec inbox internal login logout machine pb ping serve session sessions ssh status transfer wait www".split(
    " ",
  ),
)

const transliterations: Record<string, string> = {
  ß: "ss",
  æ: "ae",
  œ: "oe",
  ø: "o",
  ł: "l",
  đ: "d",
  ð: "d",
  þ: "th",
  ı: "i",
}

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

/** The error for a name a machine, or a service by its short name, in the selected workspace has (trimmed, case-insensitive). */
export function nameTakenProblem(
  name: string,
  machines: readonly { alias?: string | null }[] | undefined,
  workspaceLabel: string,
  services: readonly { name: string; scope: string }[] = [],
): string | undefined {
  const value = name.trim().replace(/-+$/, "").toLowerCase()
  if (!value) return
  const holder = machines?.some((machine) => machine.alias?.trim().toLowerCase() === value)
    ? "machine"
    : services.some((service) => service.scope === "top_level" && service.name === value)
      ? "service"
      : undefined
  return holder && `A ${holder} named ${value} already exists in ${workspaceLabel}. Choose another name.`
}

/** Where the installer is, and what it needs besides a token: an own server's address and version (PB_SERVER, PB_VERSION). */
export type Installer = { url: string; variables: string[][] }

/** The same from the client configuration. */
export const installerOf = (config: Schemas["ClientConfiguration"]): Installer => ({
  url: config.installer_base_url.replace(/\/+$/, ""),
  variables: [
    ["PB_SERVER", config.installer_server_url],
    ["PB_VERSION", config.installer_version],
  ].filter((v): v is string[] => Boolean(v[1])),
})

/** The server publishes `curl -fsSL <installer> | [PB_SERVER='…' PB_VERSION='…'] sh`: its parts, for either shell. */
export function installerFrom(bootstrapCommand: string | undefined): Installer | undefined {
  const url = bootstrapCommand?.match(/https:\/\/[^\s'"|]+/)?.[0]
  return url
    ? {
        url,
        variables: Array.from(bootstrapCommand!.matchAll(/(PB_[A-Z]+)='([^']*)'/g), ([, key, value]) => [key, value]),
      }
    : undefined
}

/**
 * One address for both shells (it serves install.sh to curl and install.ps1 to PowerShell). The same token goes to
 * either one in the installer's environment, never in a URL: `PB_TOKEN` and, for a chosen name, `PB_NAME`.
 */
export function installCommand(
  { url, variables: server }: Installer,
  shell: Shell,
  token?: string,
  name?: string,
): string {
  const variables = [...server, ...(token ? [["PB_TOKEN", token], ...(name ? [["PB_NAME", name]] : [])] : [])]
  return shell === "posix"
    ? `curl -fsSL ${url} | ${variables.map(([key, value]) => `${key}='${value}' `).join("")}sh`
    : `${variables.map(([key, value]) => `$env:${key}='${value}'; `).join("")}irm ${url} | iex`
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
