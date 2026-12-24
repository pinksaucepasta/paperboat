import type { Schemas } from "@/lib/api"
import { actionLabels, machineActions, type APIToken, type ScopeEntry } from "@/lib/policy"

/** What a token's permission rows say, in the order the console lists them. */
export const permissionDetails: Record<(typeof machineActions)[number], string> = {
  terminal: "Open terminals",
  exec: "Run commands with pb exec",
  managed_ssh: "Connect with SSH, SCP and SFTP",
  files: "Send and receive files",
  preview_manage: "Create and stop temporary tunnels",
  tunnel_manage: "Create and manage tunnels",
  private_access: "Reach machine ports privately",
  inspect: "Inspect requests through tunnels",
  replay: "Replay captured requests",
}

export const expiryChoices = [
  { id: "7", days: 7, label: "7 days" },
  { id: "30", days: 30, label: "30 days" },
  { id: "90", days: 90, label: "90 days" },
  { id: "365", days: 365, label: "1 year" },
  { id: "custom", days: 0, label: "Custom date" },
] as const

const day = 24 * 60 * 60 * 1000

/** The whole days from now to `date` (YYYY-MM-DD, the viewer's day), at least 1: the token then ends on that date. */
export function daysUntil(date: string, now: number): number {
  const [year, month, dayOfMonth] = date.split("-").map(Number)
  const end = new Date(year, month - 1, dayOfMonth, 23, 59, 59).getTime()
  return Math.max(1, Math.floor((end - now) / day))
}

/** `YYYY-MM-DD` of `now` plus `days`, in the viewer's zone, for a date input's bounds. */
export function dateInDays(days: number, now: number): string {
  const date = new Date(now + days * day)
  const pad = (n: number) => String(n).padStart(2, "0")
  return `${date.getFullYear()}-${pad(date.getMonth() + 1)}-${pad(date.getDate())}`
}

/** The scope the API takes: one entry with the chosen machines (`machine:*` for all) and actions. */
export function tokenScope(machines: string[] | "all", actions: string[]): ScopeEntry[] {
  return [
    { dst: machines === "all" ? ["machine:*"] : machines, allow: machineActions.filter((a) => actions.includes(a)) },
  ]
}

export type MachineOption = { target: string; alias: string; owner?: string; online?: boolean }

/**
 * One option per canonical machine name from the policy (`names.machines`: `alias`, or `owner email/alias`
 * when two machines shared into a team have the same alias), so a pick is always the unambiguous target.
 * `online` comes from the machine the name belongs to, matched by alias and, for a disambiguated name, owner.
 */
export function machineOptions(
  names: string[],
  machines: { alias: string; online: boolean; owner_account?: string }[],
  emails: Map<string, string>,
): MachineOption[] {
  return names.map((name) => {
    const slash = name.lastIndexOf("/")
    const owner = slash < 0 ? undefined : name.slice(0, slash)
    const alias = name.slice(slash + 1)
    const machine = machines.find(
      (m) =>
        m.alias === alias &&
        (owner === undefined || emails.get(m.owner_account ?? "")?.toLowerCase() === owner.toLowerCase()),
    )
    return { target: `machine:${name}`, alias, owner, online: machine?.online }
  })
}

/** A target in words: `tag:prod` stays, `machine:laptop` → laptop. */
export const targetName = (target: string) => target.replace(/^machine:/, "")

/** Allowed actions in plain words, e.g. "Terminal, Run commands". */
export const actionNames = (actions: string[]) =>
  machineActions
    .filter((a) => actions.includes(a))
    .map((a) => actionLabels[a])
    .join(", ")

export type AreaPermissions = Schemas["ApiTokenPermissions"]

/** The areas a limited token can be given, in the order the console lists them. Logs can only be read. */
export const tokenAreas: { id: keyof AreaPermissions; title: string; readOnly?: true }[] = [
  { id: "machines", title: "Machines" },
  { id: "tunnels", title: "Tunnels" },
  { id: "recipes", title: "Recipes" },
  { id: "config_sync", title: "Config sync" },
  { id: "env", title: "ENV" },
  { id: "access_policy", title: "Access policy" },
  { id: "members", title: "Members" },
  { id: "logs", title: "Logs", readOnly: true },
  { id: "regions_domains", title: "Regions and domains" },
]

/** Every permission of a limited token, one line each: its areas with Read or Change, and what it may do on which machines. */
export function permissionLines({
  scope,
  permissions,
}: Pick<APIToken, "scope" | "permissions">): Record<"areas" | "onMachines", [name: string, value: string][]> {
  const targets = new Map<string, Set<string>>()
  for (const { allow, dst } of scope ?? [])
    for (const action of allow) targets.set(action, new Set([...(targets.get(action) ?? []), ...dst]))
  return {
    areas: tokenAreas.flatMap(({ id, title }): [string, string][] =>
      permissions?.[id] ? [[title, permissions[id] === "change" ? "Change" : "Read"]] : [],
    ),
    onMachines: [...targets].map(([action, dst]) => [
      actionLabels[action] ?? action,
      dst.has("machine:*") ? "All machines" : [...dst].map(targetName).join(", "),
    ]),
  }
}

/** "Full access" or "Limited · 6 permissions". */
export function accessSummary(token: Pick<APIToken, "scope" | "permissions">) {
  if (!token.scope && !token.permissions) return "Full access"
  const { areas, onMachines } = permissionLines(token)
  const count = areas.length + onMachines.length
  return `Limited · ${count} ${count === 1 ? "permission" : "permissions"}`
}

/** What a limited token is sent with: each part only when something in it is chosen. */
export function tokenLimits(machines: string[] | "all", actions: string[], permissions: AreaPermissions) {
  return {
    ...(actions.length > 0 && { scope: tokenScope(machines, actions) }),
    ...(Object.keys(permissions).length > 0 && { permissions }),
  }
}
