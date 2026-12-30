"use client"

import { queryOptions } from "@tanstack/react-query"
import { allPages, api, idempotencyKey, type Data } from "@/lib/api"
import { queryKeys } from "@/lib/query-keys"
import type { components } from "@/lib/api-schema"

type Schemas = components["schemas"]
export type TeamMember = Schemas["TeamMember"]
/** What the server sends for a team: counts, never the member, grant and machine rows (they are paged). */
export type TeamSummary = Schemas["TeamTeam"]
/** A team with its rows read from the paged lists (`teamQuery`). */
export type Team = TeamSummary & {
  members: TeamMember[]
  grants: Schemas["TeamGrant"][]
  machines: Schemas["TeamMachine"][]
}
export type TeamInvitation = Schemas["TeamInvitationSummary"]
export type MachineAdmission = Schemas["TeamMachineAdmission"]
export type TeamAction = "role" | "remove" | "leave" | "transfer" | "delete" | "rename" | "env_names"
export type TeamRole = "owner" | "admin" | "billing" | "auditor" | "member"

/**
 * Team features whose server side is not deployed yet; their controls render disabled.
 * `businessRoles`: billing and auditor roles (F19, live 2026.10.23.8); `security`: the Security
 * tab (SSO, directory sync; live 2026.10.23.10).
 */
export const teamLive = { inviteRole: true, rename: true, mail: true, businessRoles: true, security: true } as const

/** Role names and what each is for (server/docs/teams-business.md "Roles"). */
export const roleLabels: Record<string, string> = {
  owner: "Owner",
  admin: "Admin",
  billing: "Billing admin",
  auditor: "Auditor",
  member: "Member",
}
export const roleDescriptions: Record<string, string> = {
  admin: "Runs the team: members, settings, machines and security",
  billing: "Plan, seats, invoices and billing details",
  auditor: "Sees what an admin sees, without changing it; reads the audit log",
  member: "Uses what the team gives them",
}
export const roleOrder: Record<string, number> = { owner: 0, admin: 1, billing: 2, auditor: 3, member: 4 }

/**
 * The roles `actor` may give `target` (teams-business.md): the owner gives any role but owner;
 * an admin manages only people without member management (not owners or admins) and never makes
 * an admin. Empty when the actor may not change the target's role.
 */
export function assignableRoles(actor: string, target: string, sells = true): string[] {
  // The billing role exists only where the server sells plans.
  const all = !teamLive.businessRoles
    ? ["admin", "member"]
    : ["admin", ...(sells ? ["billing"] : []), "auditor", "member"]
  if (target === "owner") return []
  if (actor === "owner") return all
  if (actor === "admin" && teamLive.businessRoles && target !== "admin") return all.filter((role) => role !== "admin")
  return []
}

/** Account ID → email, from members' own fields or else the invitations they accepted. */
export function memberEmails(team: Team, invitations: TeamInvitation[] | undefined) {
  const emails = new Map<string, string>()
  for (const invitation of invitations ?? [])
    if (invitation.state === "accepted" && invitation.email) emails.set(invitation.account_id, invitation.email)
  for (const member of team.members) if (member.email) emails.set(member.account_id, member.email)
  return emails
}

/** Account ID → the member's name to show: their e-mail when they have none, and beside it when two members share the name. */
export function memberNames(team: Team) {
  const shared = (name: string) => team.members.filter((member) => member.display_name === name).length > 1
  return new Map(
    team.members.map(({ account_id, display_name, email }) => [
      account_id,
      display_name
        ? email && shared(display_name)
          ? `${display_name} (${email})`
          : display_name
        : (email ?? account_id),
    ]),
  )
}

const minute = 60_000
const json = { "content-type": "application/json" }
const teamPath = (team: string) => `teams/${encodeURIComponent(team)}`

/**
 * Team changes are fenced by the team's generation. The page's copy can be a moment behind its own
 * previous change, so a change reads the generation just before it is sent.
 */
const freshGeneration = async (team: Pick<TeamSummary, "team_id">) =>
  (await api<TeamSummary>(teamPath(team.team_id))).generation

/** Every row of a team list (`members`, `grants`, `machines`). */
const teamRows = <T>(team: string, list: string, signal: AbortSignal) =>
  allPages<T>(`${teamPath(team)}/${list}`, {}, signal)

export const teamQuery = (team: string) =>
  queryOptions({
    queryKey: queryKeys.team(team),
    queryFn: async ({ signal }): Promise<Team> => {
      const [summary, members, grants, machines] = await Promise.all([
        api<TeamSummary>(teamPath(team), { signal }),
        teamRows<TeamMember>(team, "members", signal),
        teamRows<Schemas["TeamGrant"]>(team, "grants", signal),
        teamRows<Schemas["TeamMachine"]>(team, "machines", signal),
      ])
      return { ...summary, members, grants, machines }
    },
    staleTime: minute,
  })

/** Members whose name or e-mail has `q`, searched on the server; without it the first ones. */
export const memberSearchQuery = (team: string, q: string) =>
  queryOptions({
    queryKey: [...queryKeys.team(team), "members", q],
    queryFn: ({ signal }) =>
      api<Data<"/v1/teams/{team_id}/members">>(
        `${teamPath(team)}/members?${new URLSearchParams({ limit: "20", active: "true", ...(q && { q }) })}`,
        { signal },
      ),
    staleTime: 30_000,
  })

/** Invitations a team has sent; the page shows the pending ones. */
export const teamInvitationsQuery = (team: string) =>
  queryOptions({
    queryKey: queryKeys.teamInvitations(team),
    queryFn: ({ signal }) => allPages<TeamInvitation>(`${teamPath(team)}/invitations`, {}, signal),
    staleTime: minute,
  })

/** Invitations sent to the signed-in user, from any team. */
export const myInvitationsQuery = queryOptions({
  queryKey: queryKeys.myInvitations,
  // `direction=received` is the server default once the mail producer ships; until then the page
  // also filters out invitations the user sent.
  queryFn: ({ signal }) => allPages<TeamInvitation>("team-invitations", {}, signal),
  staleTime: minute,
})

export function createTeam(teamId: string, name: string) {
  return api<TeamSummary>("teams", {
    method: "POST",
    headers: json,
    body: JSON.stringify({ operation_id: idempotencyKey(), team_id: teamId, name }),
  })
}

/**
 * Creating a team is paying first (NOTES.md "Teams"): the server returns Checkout for the seats,
 * and the team exists once payment succeeds. Used when `billingLive.paidTeamCreate` is on.
 */
export async function createPaidTeam(
  teamId: string,
  name: string,
  seats: number,
  interval: "month" | "year",
  key: string,
  termsVersion: string,
) {
  const back = `${window.location.origin}/team`
  // The server wants the operation ID and the Idempotency-Key to match; a retry of the same form
  // reuses them, so an unknown outcome cannot create two orders.
  const { url } = await api<{ url: string }>("teams", {
    method: "POST",
    headers: { ...json, "idempotency-key": key },
    body: JSON.stringify({
      operation_id: key,
      team_id: teamId,
      name,
      seats,
      interval,
      success_url: `${back}?created=${encodeURIComponent(teamId)}`,
      cancel_url: back,
      terms_version: termsVersion,
    }),
  })
  return url
}

/** Invites by email; the person can accept after signing up with that address. */
export function inviteMember(team: TeamSummary, email: string, role: TeamRole = "member") {
  return api<Data<"/v1/teams/{team_id}/invitations", "post">>(`${teamPath(team.team_id)}/invitations`, {
    method: "POST",
    headers: json,
    body: JSON.stringify({
      operation_id: idempotencyKey(),
      expected_generation: team.generation,
      email,
      ...(teamLive.inviteRole && role !== "member" ? { role } : {}),
    }),
  })
}

export async function cancelInvitation(team: TeamSummary, invitation: string) {
  const expected_generation = await freshGeneration(team)
  return api<unknown>(`${teamPath(team.team_id)}/invitations/${encodeURIComponent(invitation)}/cancel`, {
    method: "POST",
    headers: json,
    body: JSON.stringify({ operation_id: idempotencyKey(), expected_generation }),
  })
}

/** Sends the email again, or makes a new link where mail is off, and gives the invitation a fresh 30 days; the server allows one mail a minute. */
export function resendInvitation(team: TeamSummary, invitation: string) {
  return api<Data<"/v1/teams/{team_id}/invitations/{invitation_id}/resend", "post">>(
    `${teamPath(team.team_id)}/invitations/${encodeURIComponent(invitation)}/resend`,
    {
      method: "POST",
      headers: json,
      body: JSON.stringify({ operation_id: idempotencyKey() }),
    },
  )
}

export function answerInvitation(invitation: string, answer: "accept" | "decline") {
  return api<unknown>(`team-invitations/${encodeURIComponent(invitation)}/${answer}`, {
    method: "POST",
    headers: json,
    body: JSON.stringify({ operation_id: idempotencyKey() }),
  })
}

/** Role change, remove, leave, transfer ownership and delete: one endpoint, fenced by generation. */
export async function teamAction(
  team: TeamSummary,
  action: TeamAction,
  fields: {
    account_id?: string
    role?: string
    confirmation?: string
    name?: string
    env_names_listable?: boolean
  } = {},
) {
  const expected_generation = await freshGeneration(team)
  return api<TeamSummary>(`${teamPath(team.team_id)}/actions`, {
    method: "POST",
    headers: json,
    body: JSON.stringify({ operation_id: idempotencyKey(), expected_generation, action, ...fields }),
  })
}

/**
 * Shares one of your machines with a team ("share": it waits for an owner or admin where the team asks for that) and
 * stops it or withdraws the request ("unshare"); an owner or admin answers a request ("approve", "decline").
 */
export async function changeTeamMachine(
  team: Pick<TeamSummary, "team_id">,
  machineId: string,
  action: "share" | "approve" | "decline" | "unshare",
) {
  const expected_generation = await freshGeneration(team)
  return api<TeamSummary>(`${teamPath(team.team_id)}/machines`, {
    method: "POST",
    headers: json,
    body: JSON.stringify({
      operation_id: idempotencyKey(),
      expected_generation,
      machine_id: machineId,
      action,
    }),
  })
}

/** Where a machine stands in a team: in it, or waiting for an owner or admin to accept it. */
export const teamMachinesQuery = (team: string) =>
  queryOptions({
    // Under the team's key, so a change to the team reads it again.
    queryKey: [...queryKeys.team(team), "machines"],
    queryFn: async ({ signal }) => {
      const [summary, machines] = await Promise.all([
        api<TeamSummary>(teamPath(team), { signal }),
        teamRows<Schemas["TeamMachine"]>(team, "machines", signal),
      ])
      return {
        suspended: summary.suspended,
        shared: machines.filter((machine) => machine.active).map((machine) => machine.machine_id),
        waiting: (summary.machine_requests ?? []).filter((r) => r.state === "pending").map((r) => r.machine_id),
      }
    },
    staleTime: minute,
  })

/** What a member can do on a team machine, in the order the grant dialog lists them. */
export const machineCapabilities = [
  { id: "terminal", label: "Terminal", hint: "Open terminals and see their output." },
  { id: "exec", label: "Run commands", hint: "Run a command and read its output." },
  { id: "managed_ssh", label: "SSH, SCP and SFTP", hint: "Connect with ssh and copy files with scp, sftp and rsync." },
  { id: "files", label: "Files and transfers", hint: "Send files to and receive files from the machine." },
  { id: "tunnel_manage", label: "Tunnels", hint: "Create, change and remove its tunnels." },
  {
    id: "private_access",
    label: "Private network access",
    hint: "Reach its services (ports 80, 443 and 1024 and up) over the private network, encrypted end to end.",
  },
] as const

export type MachineCapability = (typeof machineCapabilities)[number]["id"]

/** Who has access to each team machine, as the access policy decides it. */
export const machineAccessQuery = (team: string) =>
  queryOptions({
    // Under the team's key, so a change to the team reads it again; a saved policy changes it too, so it is never fresh.
    queryKey: [...queryKeys.team(team), "machine-access"],
    queryFn: ({ signal }) => teamRows<Schemas["TeamMachineAccessRow"]>(team, "machine-access", signal),
    staleTime: 0,
  })

/** What everybody in the team and each of `accounts` may do on one machine. */
export const machineAccessOfQuery = (team: string, machine: string, accounts: string[]) =>
  queryOptions({
    queryKey: [...queryKeys.team(team), "machine-access", machine, accounts],
    queryFn: ({ signal }) =>
      api<Schemas["TeamMachineAccess"]>(
        `${teamPath(team)}/machine-access/${encodeURIComponent(machine)}?${new URLSearchParams(
          accounts.map((account) => ["account_id", account]),
        )}`,
        { signal },
      ),
    staleTime: 0,
  })

export type MachineAccessEntry = Pick<Schemas["TeamMachineAccess"]["items"][number], "granted" | "policy" | "blocked">

/** The people one access change can be about (the server's limit). */
export const maximumAccessPeople = 100

/**
 * One action's box for the chosen people: ticked when all of them have it, mixed when only some do, fixed when the
 * policy gives it to all of them or takes it from all of them. `touched` is what the person ticked (true) or cleared (false).
 */
export function accessBox<Entry extends MachineAccessEntry>(
  entries: Entry[],
  id: MachineCapability,
  touched: boolean | undefined,
) {
  const byPolicy = entries.filter((entry) => entry.policy.includes(id))
  const blocked = entries.filter((entry) => entry.blocked.includes(id))
  const have = entries.filter(
    (entry) => entry.policy.includes(id) || (entry.granted.includes(id) && !entry.blocked.includes(id)),
  ).length
  const given = entries.length > 0 && byPolicy.length === entries.length
  const denied = entries.length > 0 && blocked.length === entries.length
  return {
    byPolicy,
    blocked,
    fixed: given || denied,
    checked: given || (!denied && (touched ?? (entries.length > 0 && have === entries.length))),
    mixed: touched === undefined && have > 0 && have < entries.length,
  }
}

/** The blocked ports in words: one line for the ports that are blocked for the same of the chosen people. */
export function blockedPorts<Entry>(entries: Entry[], portsOf: (entry: Entry) => string) {
  const people = entries.map((entry) => ({
    entry,
    ranges: (portsOf(entry).match(/[^,]+/g) ?? []).map((range) => {
      const [from, to = from] = range.split("-").map(Number)
      return { from, to }
    }),
  }))
  // Where somebody's range begins or has ended: between two of these, every port is blocked for the same people.
  const edges = [...new Set(people.flatMap(({ ranges }) => ranges.flatMap(({ from, to }) => [from, to + 1])))].sort(
    (a, b) => a - b,
  )
  const lines = new Map<string, { ports: string[]; people: Entry[] }>()
  for (const [i, from] of edges.entries()) {
    const to = edges[i + 1] - 1
    const blocked = people.filter(({ ranges }) => ranges.some((range) => range.from <= from && to <= range.to))
    if (!blocked.length) continue
    const key = blocked.map((person) => people.indexOf(person)).join()
    const line = lines.get(key) ?? { ports: [], people: blocked.map(({ entry }) => entry) }
    line.ports.push(from === to ? `${from}` : `${from}-${to}`)
    lines.set(key, line)
  }
  return [...lines.values()].map(({ ports, people }) => ({
    text: `${ports.length > 1 || ports[0].includes("-") ? "Ports" : "Port"} ${ports.join(", ")}`,
    people,
  }))
}

/** Which of the `chosen` people a line is about, by name up to two; nothing when it is about all of them. */
export function whichPeople(names: string[], chosen: number) {
  if (names.length === chosen) return ""
  return names.length > 2 ? `${names.length} of the ${chosen} people you chose` : names.join(" and ")
}

/** What saving sends: only the touched actions that change something for somebody chosen. */
export function accessChange(entries: MachineAccessEntry[], touched: Partial<Record<MachineCapability, boolean>>) {
  const ids = machineCapabilities.map((capability) => capability.id)
  return {
    add: ids.filter(
      (id) => touched[id] === true && entries.some((e) => !e.policy.includes(id) && !e.granted.includes(id)),
    ),
    remove: ids.filter(
      (id) =>
        touched[id] === false &&
        entries.some((e) => e.granted.includes(id)) &&
        !entries.every((e) => e.policy.includes(id)),
    ),
  }
}

/** Gives and takes actions on a team machine for everybody (`accounts` empty) or for each of `accounts`: all or nothing. */
export async function changeMachineAccess(
  team: Pick<TeamSummary, "team_id">,
  machineId: string,
  accounts: string[],
  change: ReturnType<typeof accessChange>,
) {
  const expected_generation = await freshGeneration(team)
  return api<TeamSummary>(`${teamPath(team.team_id)}/machine-access`, {
    method: "POST",
    headers: json,
    body: JSON.stringify({
      operation_id: idempotencyKey(),
      expected_generation,
      machine_id: machineId,
      ...(accounts.length ? { account_ids: accounts } : { everyone: true }),
      ...change,
    }),
  })
}

/** The server's team ID rule: lowercase letters, digits and inner dashes, 1–63. */
export const teamIdPattern = /^[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?$/
/** Why the server refuses a team ID; undefined when it takes it. */
export function teamIdProblem(id: string) {
  if (id === "personal") return "“personal” is reserved."
  if (teamIdPattern.test(id)) return
  if (id.length > 63) return "Use at most 63 characters."
  return "Start and end with a letter or number."
}

/**
 * Moves a machine between Personal and the team: `transfer_to_team` makes the team its owner (its
 * enroller), `transfer_to_personal` gives it back. The server wants the machine's ID as confirmation.
 */
export async function moveMachine(
  team: Pick<TeamSummary, "team_id">,
  machineId: string,
  action: "transfer_to_team" | "transfer_to_personal",
) {
  const expected_generation = await freshGeneration(team)
  return api<TeamSummary>(`${teamPath(team.team_id)}/machines`, {
    method: "POST",
    headers: json,
    body: JSON.stringify({
      operation_id: idempotencyKey(),
      expected_generation,
      machine_id: machineId,
      action,
      confirmation: machineId,
    }),
  })
}

/** Attaches one of your tunnels to a team you run, or detaches it; nobody can use it until granted. */
export async function attachResource(team: Pick<TeamSummary, "team_id">, id: string, active: boolean) {
  const expected_generation = await freshGeneration(team)
  return api<TeamSummary>(`${teamPath(team.team_id)}/resources`, {
    method: "POST",
    headers: json,
    body: JSON.stringify({
      operation_id: idempotencyKey(),
      expected_generation,
      resource_kind: "tunnel",
      resource_id: id,
      active,
    }),
  })
}

export type GrantKind = "env" | "tunnel"
/** What a grant lets a member do, per kind, in plain words (the server's permission names). */
export const grantPermissions: Record<GrantKind, { id: string; label: string }[]> = {
  env: [
    { id: "read", label: "Read names" },
    { id: "write", label: "Change variables" },
  ],
  tunnel: [
    { id: "use", label: "Open" },
    { id: "manage", label: "Manage" },
    { id: "inspect", label: "Inspect requests" },
    { id: "replay", label: "Replay requests" },
  ],
}

/** Gives a member a permission on an attached resource (the team's ENV is its own ID), or takes it away. */
export async function setResourceGrant(
  team: Pick<TeamSummary, "team_id">,
  grant: { account: string; kind: GrantKind; resource: string; permission: string },
  active: boolean,
) {
  const expected_generation = await freshGeneration(team)
  return api<TeamSummary>(`${teamPath(team.team_id)}/grants`, {
    method: "POST",
    headers: json,
    body: JSON.stringify({
      operation_id: idempotencyKey(),
      expected_generation,
      account_id: grant.account,
      resource_kind: grant.kind,
      resource_id: grant.resource,
      permission: grant.permission,
      active,
    }),
  })
}
