"use client"

import { queryOptions } from "@tanstack/react-query"
import { api, idempotencyKey, type Data } from "@/lib/api"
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

/** Every row of a team list (`members`, `grants`, `machines`), 200 per page, bounded at 50 pages. */
async function teamRows<T>(team: string, list: string, signal: AbortSignal): Promise<T[]> {
  const rows: T[] = []
  let cursor = ""
  // Safety cap: 100 pages of 200 rows, room for a 10,000-member team.
  for (let page = 0; page < 100; page++) {
    const query = new URLSearchParams({ limit: "200", ...(cursor && { cursor }) })
    const next = await api<{ items: T[]; next_cursor?: string }>(`${teamPath(team)}/${list}?${query}`, { signal })
    rows.push(...next.items)
    if (!next.next_cursor) return rows
    cursor = next.next_cursor
  }
  throw new Error(`The team’s ${list} list is too long to load.`)
}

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

/** Invitations a team has sent; the page shows the pending ones. */
export const teamInvitationsQuery = (team: string) =>
  queryOptions({
    queryKey: queryKeys.teamInvitations(team),
    queryFn: async ({ signal }) =>
      (await api<Data<"/v1/teams/{team_id}/invitations">>(`${teamPath(team)}/invitations`, { signal })).items,
    staleTime: minute,
  })

/** Invitations sent to the signed-in user, from any team. */
export const myInvitationsQuery = queryOptions({
  queryKey: queryKeys.myInvitations,
  // `direction=received` is the server default once the mail producer ships; until then the page
  // also filters out invitations the user sent.
  queryFn: async ({ signal }) => (await api<Data<"/v1/team-invitations">>("team-invitations", { signal })).items,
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

/**
 * Sets what the whole team (`account` empty) or one member may do on a team machine. `capabilities`
 * is the complete set; turning access off sends the previous set with `active: false`.
 */
export async function grantMachine(
  team: TeamSummary,
  machineId: string,
  audience: { account?: string },
  capabilities: string[],
  active: boolean,
) {
  const expected_generation = await freshGeneration(team)
  return api<TeamSummary>(`${teamPath(team.team_id)}/machine-grants`, {
    method: "POST",
    headers: json,
    body: JSON.stringify({
      operation_id: idempotencyKey(),
      expected_generation,
      machine_id: machineId,
      audience: audience.account ? "selected_member" : "all_members",
      ...(audience.account ? { account_id: audience.account } : {}),
      capabilities,
      active,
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
