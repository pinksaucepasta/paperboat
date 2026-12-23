"use client"

import { CaretDownIcon, CrownSimpleIcon, SignOutIcon, UserMinusIcon } from "@phosphor-icons/react"
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query"
import Link from "next/link"
import { useSearchParams } from "next/navigation"
import { useState } from "react"
import { clientConfigQuery, meQuery, useApiQuery, useWorkspace, workspacesQuery, type Me, type Workspace } from "@/lib/api"
import { billingKey, billingQuery, notLiveTitle, seatsUsedLabel } from "@/lib/billing"
import {
  changeTeamMachine,
  assignableRoles,
  cancelInvitation,
  resendInvitation,
  memberEmails,
  roleDescriptions,
  roleLabels,
  roleOrder,
  teamAction,
  teamInvitationsQuery,
  teamLive,
  teamPageLink,
  teamQuery,
  type Team,
  type TeamInvitation,
  type TeamMember,
  type TeamRole,
} from "@/lib/teams"
import { setWorkspace } from "@/lib/workspace"
import { cn } from "@/lib/utils"
import { CopyButton, CopyText } from "@/components/copy-button"
import { InviteDialog } from "@/components/team/invite-dialog"
import { TeamConfigDefault } from "@/components/team/team-config-default"
import { TeamSecurity } from "@/components/team/team-security"
import { RecordingSettings } from "@/components/recordings/recording-settings"
import { TeamStorage } from "@/components/team/team-storage"
import { RowMenus, type Entry } from "@/components/row-menus"
import { ConfirmAction, ListToolbar } from "@/components/list-toolbar"
import { PageTabs, tabPanelProps } from "@/components/page-tabs"
import { Time } from "@/components/time"
import { MachineAccess } from "@/components/team/machine-access"
import { DangerZone as DangerZonePanel, Section, SettingRow } from "@/components/section"
import { Avatar, AvatarFallback } from "@/components/ui/avatar"
import { Badge } from "@/components/ui/badge"
import { LoadError } from "@/components/load-error"
import { Button } from "@/components/ui/button"
import { Input } from "@/components/ui/input"
import { Skeleton } from "@/components/ui/skeleton"
import { Switch } from "@/components/ui/switch"
import { ListSkeleton, TableRowsSkeleton } from "@/components/skeletons"
import {
  DropdownMenu,
  DropdownMenuContent,
  DropdownMenuRadioGroup,
  DropdownMenuRadioItem,
  DropdownMenuTrigger,
} from "@/components/ui/dropdown-menu"
import { ErrorMessage, errorToast } from "@/components/error-reference"
import { useShellState } from "@/lib/use-shell-state"

/**
 * Who can do what, from the server's rules (teams/service.go Mutate, teams-business.md). A member
 * managed by the company directory changes role only through the directory, and can always leave.
 */
function permissions(actor: TeamRole, target: TeamMember, you: boolean) {
  const owner = actor === "owner"
  const managed = Boolean(target.directory_managed)
  const roles = you || managed ? [] : assignableRoles(actor, target.role)
  return {
    roles,
    transfer: owner && !you && !managed,
    remove: !you && !managed && target.role !== "owner" && (owner || (actor === "admin" && target.role !== "admin")),
    leave: you && actor !== "owner",
  }
}

function useRefreshTeam(teamId: string) {
  const queryClient = useQueryClient()
  return () =>
    Promise.all([
      queryClient.invalidateQueries({ queryKey: teamQuery(teamId).queryKey }),
      queryClient.invalidateQueries({ queryKey: teamInvitationsQuery(teamId).queryKey }),
      // Pending invitations hold seats, so seat counts change with them.
      queryClient.invalidateQueries({ queryKey: billingKey(teamId) }),
    ])
}

type TeamTab = "members" | "security" | "recordings" | "storage"
const tabTitles = { members: "Members", security: "Security", recordings: "Recordings", storage: "Storage" }

/**
 * The tabs a role sees. Security (SSO, directory) and recording settings are for the owner and admins to change and
 * auditors to see; the team's bucket is for the owner and admins only.
 */
function teamTabs(role: TeamRole): TeamTab[] {
  if (role === "owner" || role === "admin")
    return teamLive.security ? ["members", "security", "recordings", "storage"] : ["members", "recordings", "storage"]
  if (role === "auditor") return teamLive.security ? ["members", "security", "recordings"] : ["members", "recordings"]
  return ["members"]
}

function TeamTabs({ team, role, tab }: { team: string; role: TeamRole; tab: TeamTab }) {
  const tabs = teamTabs(role)
  if (tabs.length < 2) return null
  return (
    <div className="-mb-4">
      <PageTabs
        label="Team"
        value={tab}
        tabs={tabs.map((id) => ({
          id,
          title: tabTitles[id],
          href: id === "members" ? "/team" : `/team?team=${encodeURIComponent(team)}&tab=${id}`,
        }))}
      />
    </div>
  )
}

export function TeamManage({ workspace }: { workspace: Workspace }) {
  const team = useApiQuery(teamQuery(workspace.id))
  const invitations = useApiQuery(teamInvitationsQuery(workspace.id))
  const billing = useApiQuery(billingQuery(workspace))
  const me = useApiQuery(meQuery)
  const [view, setView] = useShellState<"members" | "invitations">("team/team-members.tsx:view", "members")
  const [search, setSearch] = useShellState("team/team-members.tsx:search", "")
  const [inviting, setInviting] = useShellState("team/team-members.tsx:inviting", false)
  const params = useSearchParams()
  const tabParam = params.get("tab")
  // `?q=` (a person found in search) starts the search; typing takes over.
  const linked = params.get("q") ?? ""
  const [seenLink, setSeenLink] = useState("")
  if (linked !== seenLink) {
    setSeenLink(linked)
    setSearch(linked)
  }
  const tab = tabParam === "security" || tabParam === "recordings" || tabParam === "storage" ? tabParam : "members"

  if (team.isPending || me.isPending) return <TeamSkeleton workspace={workspace} tab={tab} />
  if (team.isError) return <LoadError what="the team" error={team.error} retry={() => team.refetch()} />
  if (!me.data) return null

  const emails = memberEmails(team.data, invitations.data)
  emails.set(me.data.id, me.data.email)
  const actor = (team.data.members.find((m) => m.account_id === me.data!.id)?.role ?? "member") as TeamRole
  // Members and settings are managed by the owner and admins; billing admins and auditors only see them.
  const admin = actor === "owner" || actor === "admin"
  const query = search.trim().toLowerCase()
  const members = team.data.members
    .filter((m) => m.active)
    .sort(
      (a, b) =>
        roleOrder[a.role] - roleOrder[b.role] ||
        (emails.get(a.account_id) ?? "").localeCompare(emails.get(b.account_id) ?? ""),
    )
  const pending = (invitations.data ?? []).filter((i) => i.state === "pending")
  const matches = (...texts: (string | undefined)[]) => !query || texts.some((t) => t?.toLowerCase().includes(query))
  const shownMembers = members.filter((m) => matches(emails.get(m.account_id), m.display_name))
  const shownInvites = pending.filter((i) => matches(i.email))
  const seats = billing.data && billing.data.seats_bought
  // The server counts seats (members plus invitations that hold one).
  const usedSeats = billing.data?.seats_used ?? members.length
  const freeSeats = billing.data ? Math.max(0, billing.data.seats_bought - billing.data.seats_used) : undefined
  const name = team.data.display_name || team.data.team_id
  const tabs = teamTabs(actor)
  const shows = (id: TeamTab) => tab === id && tabs.includes(id)

  return (
    <div className="flex flex-col gap-10">
      <header className="flex flex-wrap items-center gap-4">
        <TeamAvatar name={name} />
        <div className="flex min-w-0 flex-1 flex-col gap-1">
          <h1 className="min-w-0 font-heading text-2xl font-semibold tracking-tight wrap-anywhere">{name}</h1>
          <p className="flex flex-wrap items-center gap-x-2 text-sm text-muted-foreground">
            <span>
              {members.length} {members.length === 1 ? "member" : "members"}
            </span>
            {seats ? (
              <>
                <span aria-hidden className="max-sm:hidden">·</span>
                <Link href="/billing" className="hover:text-foreground hover:underline">
                  {seatsUsedLabel(usedSeats, seats)}
                </Link>
              </>
            ) : null}
            <span aria-hidden className="max-sm:hidden">·</span>
            <span>Your role: {roleLabels[actor]}</span>
          </p>
        </div>
        {admin && (
          <Button size="lg" disabled={team.data.suspended} onClick={() => setInviting(true)}>
            Invite members
          </Button>
        )}
      </header>

      {team.data.suspended && <SuspendedNotice owner={actor === "owner"} />}

      <TeamTabs team={team.data.team_id} role={actor} tab={tab} />
      {shows("security") ? (
        <TeamSecurity team={team.data} emails={emails} />
      ) : shows("recordings") ? (
        <RecordingSettings team={team.data} emails={emails} admin={admin} owner={actor === "owner"} />
      ) : shows("storage") ? (
        <TeamStorage team={team.data.team_id} admin={admin} />
      ) : (
        <>
          <MachineRequests team={team.data} admin={admin} me={me.data} />

          <section className="flex flex-col gap-6">
            <PageTabs
              id="people"
              label="People"
              value={view}
              onChange={setView}
              tabs={[
                { id: "members", title: "Members", count: members.length },
                ...(admin ? [{ id: "invitations" as const, title: "Invitations", count: pending.length }] : []),
              ]}
            />
            <div {...tabPanelProps(view, "people")} className="flex flex-col gap-3">
              <ListToolbar search={{ value: search, onChange: setSearch, placeholder: "Search by name or email" }} />
              {view === "members" ? (
                <MembersTable team={team.data} members={shownMembers} emails={emails} me={me.data} actor={actor} />
              ) : invitations.isError ? (
                <LoadError what="invitations" error={invitations.error} retry={() => invitations.refetch()} />
              ) : (
                <InvitationsTable team={team.data} invitations={shownInvites} emails={emails} me={me.data} />
              )}
            </div>
          </section>

          <MachineAccess team={team.data} admin={admin} accountId={me.data.id} emails={emails} />

          {admin && <TeamSettings team={team.data} owner={actor === "owner"} />}
          {admin && <TeamConfigDefault team={team.data.team_id} />}
          <DangerZone team={team.data} owner={actor === "owner"} />
        </>
      )}
      <InviteDialog
        team={team.data}
        owner={actor === "owner"}
        freeSeats={freeSeats}
        open={inviting}
        onOpenChange={setInviting}
      />
    </div>
  )
}

/** A suspended team keeps its members but nothing else works (409 team_suspended on changes). */
function SuspendedNotice({ owner }: { owner: boolean }) {
  return (
    <div className="flex flex-wrap items-center justify-between gap-4 rounded-lg bg-destructive/5 px-4 py-3 text-sm dark:bg-destructive/10">
      <span className="text-destructive">
        This team is suspended: members, machines and sharing are paused until the owner restores it.
      </span>
      {owner ? (
        <Button nativeButton={false} render={<Link href="/billing" />}>
          Restore billing
        </Button>
      ) : (
        <span className="text-muted-foreground">Ask the team owner to restore the team.</span>
      )}
    </div>
  )
}

/** The team's name, your role and its tabs, which the workspace already says, over placeholders for the rest. */
function TeamSkeleton({ workspace, tab }: { workspace: Workspace; tab: TeamTab }) {
  const role = workspace.role as TeamRole
  const admin = role === "owner" || role === "admin"
  return (
    <div className="flex flex-col gap-10">
      <header className="flex flex-wrap items-center gap-4">
        <TeamAvatar name={workspace.name} />
        <div className="flex min-w-0 flex-1 flex-col gap-1">
          <h1 className="min-w-0 font-heading text-2xl font-semibold tracking-tight wrap-anywhere">{workspace.name}</h1>
          <p className="flex flex-wrap items-center gap-x-2 text-sm text-muted-foreground">
            {/* Members, then seats: two lines on a phone, like the loaded header. */}
            <Skeleton className="my-1 h-3 w-20" />
            <span aria-hidden className="max-sm:hidden">·</span>
            <Skeleton className="my-1 h-3 w-28" />
            <span aria-hidden className="max-sm:hidden">·</span>
            <span>Your role: {roleLabels[role]}</span>
          </p>
        </div>
        {admin && (
          <Button size="lg" tabIndex={-1} aria-hidden className="pointer-events-none">
            Invite members
          </Button>
        )}
      </header>
      <TeamTabs team={workspace.id} role={role} tab={tab} />
      {tab === "members" ? (
        <section className="flex flex-col gap-6">
          <PageTabs
            label="People"
            value="members"
            tabs={[
              { id: "members", title: "Members", count: undefined },
              ...(admin ? [{ id: "invitations", title: "Invitations", count: undefined }] : []),
            ]}
          />
          <div className="flex flex-col gap-3">
            <ListToolbar search={{ value: "", onChange: () => {}, placeholder: "Search by name or email" }} />
            <table className="w-full table-fixed text-sm">
              {membersHead}
              <tbody className="divide-y divide-divider">
                <TableRowsSkeleton
                  rows={4}
                  columns={[
                    { bar: "w-32", second: "w-40" },
                    { bar: "w-16" },
                    { className: "hidden md:table-cell", bar: "w-20" },
                    { empty: true },
                  ]}
                />
              </tbody>
            </table>
          </div>
        </section>
      ) : (
        <ListSkeleton rows={4} />
      )}
    </div>
  )
}

function TeamAvatar({ name }: { name: string }) {
  return (
    <Avatar className="size-12 rounded-lg">
      <AvatarFallback className="rounded-lg bg-primary/12 text-lg font-semibold text-primary dark:text-foreground">
        {name.slice(0, 1).toUpperCase()}
      </AvatarFallback>
    </Avatar>
  )
}

function Person({ email, name, you }: { email?: string; name?: string; you?: boolean }) {
  const label = name || email || "Pending sign-in"
  return (
    <div className="flex min-w-0 items-center gap-3">
      <Avatar className="size-8 max-sm:hidden">
        <AvatarFallback className="bg-muted text-xs font-medium">
          {(name || email || "?").slice(0, 2).toUpperCase()}
        </AvatarFallback>
      </Avatar>
      <div className="flex min-w-0 flex-col">
        <span className="flex items-center gap-2 font-medium">
          <span className="truncate">{label}</span>
          {you && (
            <Badge variant="secondary" className="trim-cap">
              You
            </Badge>
          )}
        </span>
        {name && email && <span className="truncate text-xs text-muted-foreground">{email}</span>}
      </div>
    </div>
  )
}

/** The members table's columns, the same while it loads. */
const membersHead = (
  <>
      <colgroup>
        <col />
        <col className="w-32 sm:w-36" />
        <col className="hidden w-36 md:table-column" />
        <col className="w-12" />
      </colgroup>
      <thead className="border-b border-divider text-left text-xs text-muted-foreground">
        <tr className="[&>th]:h-9 [&>th]:px-3 [&>th]:font-normal">
          <th>Member</th>
          <th>Role</th>
          <th className="hidden md:table-cell">Joined</th>
          <th aria-label="Actions" />
        </tr>
      </thead>
  </>
)

function MembersTable({
  team,
  members,
  emails,
  me,
  actor,
}: {
  team: Team
  members: TeamMember[]
  emails: Map<string, string>
  me: Me
  actor: TeamRole
}) {
  return (
    <table className="w-full table-fixed text-sm">
      {membersHead}
      <tbody className="divide-y divide-divider">
        {members.map((member) => (
          <MemberRow
            key={member.account_id}
            team={team}
            member={member}
            email={emails.get(member.account_id)}
            you={member.account_id === me.id}
            actor={actor}
          />
        ))}
      </tbody>
      {members.length === 0 && (
        <caption className="caption-bottom py-12 text-sm text-muted-foreground">No members match</caption>
      )}
    </table>
  )
}

function MemberRow({
  team,
  member,
  email,
  you,
  actor,
}: {
  team: Team
  member: TeamMember
  email?: string
  you: boolean
  actor: TeamRole
}) {
  const [confirm, setConfirm] = useShellState<"remove" | "transfer" | "leave" | null>(
    `team/team-members.tsx:confirm:${member.account_id}`,
    null,
  )
  const refresh = useRefreshTeam(team.team_id)
  const can = permissions(actor, member, you)
  const role = useMutation({
    mutationFn: (next: string) => teamAction(team, "role", { account_id: member.account_id, role: next }),
    onSuccess: refresh,
  })
  const who = member.display_name || email || "this member"
  // The row's "…" and right-click menu (RowMenus), as on every table.
  const entries: Entry[] = [
    ...(can.transfer
      ? [
          {
            kind: "item" as const,
            label: "Transfer ownership",
            icon: CrownSimpleIcon,
            onSelect: () => setConfirm("transfer"),
          },
        ]
      : []),
    ...(can.remove
      ? [
          {
            kind: "item" as const,
            label: "Remove from team",
            icon: UserMinusIcon,
            destructive: true,
            onSelect: () => setConfirm("remove"),
          },
        ]
      : []),
    ...(can.leave
      ? [
          {
            kind: "item" as const,
            label: "Leave team",
            icon: SignOutIcon,
            destructive: true,
            onSelect: () => setConfirm("leave"),
          },
        ]
      : []),
  ]
  const dialogs = (
    <>
      <ConfirmAction
        open={confirm === "remove"}
        onOpenChange={(open) => !open && setConfirm(null)}
        title={`Remove ${who}?`}
        description={`${who} loses access to the team’s machines, environment and config now. The seat stays in the plan until its end date and can be reused.`}
        action="Remove"
        pending="Removing…"
        mutation={{
          mutationFn: () => teamAction(team, "remove", { account_id: member.account_id }),
          onSuccess: refresh,
        }}
      />
      <ConfirmAction
        open={confirm === "transfer"}
        onOpenChange={(open) => !open && setConfirm(null)}
        title={`Make ${who} the owner?`}
        description={`${who} becomes owner with billing and delete rights. You become a member; only ${who} can give ownership back.`}
        action="Transfer ownership"
        pending="Transferring…"
        mutation={{
          mutationFn: () => teamAction(team, "transfer", { account_id: member.account_id }),
          onSuccess: refresh,
        }}
      />
      {confirm === "leave" && <LeaveDialog team={team} onClose={() => setConfirm(null)} />}
    </>
  )
  const row = (actions: React.ReactNode) => (
    <tr className="group relative transition-colors hover:bg-surface data-popup-open:bg-surface [&>td]:h-14 [&>td]:px-3">
      <td>
        <Person email={email} name={member.display_name} you={you} />
      </td>
      <td>
        {can.roles.length ? (
          <DropdownMenu>
            <DropdownMenuTrigger className="flex items-center gap-1 rounded-sm whitespace-nowrap text-muted-foreground outline-none hover:text-foreground focus-visible:ring-2 focus-visible:ring-ring/30">
              {roleLabels[member.role]}
              <CaretDownIcon className="size-3" />
            </DropdownMenuTrigger>
            <DropdownMenuContent align="start" className="min-w-64">
              <DropdownMenuRadioGroup value={member.role} onValueChange={(next) => role.mutate(next as string)}>
                {can.roles.map((value) => (
                  <DropdownMenuRadioItem key={value} value={value}>
                    <span className="flex flex-col">
                      {roleLabels[value]}
                      <span className="text-xs text-muted-foreground">{roleDescriptions[value]}</span>
                    </span>
                  </DropdownMenuRadioItem>
                ))}
              </DropdownMenuRadioGroup>
            </DropdownMenuContent>
          </DropdownMenu>
        ) : (
          <span className="text-muted-foreground">{roleLabels[member.role] ?? member.role}</span>
        )}
        {member.directory_managed && (
          <Badge variant="outline" className="mt-1 block w-fit font-normal text-muted-foreground">
            Managed by directory
          </Badge>
        )}
        {role.isError && (
          <span className="block text-xs text-destructive">
            <ErrorMessage error={role.error} />
          </span>
        )}
      </td>
      <td className="hidden text-muted-foreground md:table-cell">
        {member.joined_at ? <Time iso={member.joined_at} relative /> : "—"}
      </td>
      <td className="text-right">{actions}</td>
    </tr>
  )
  if (!entries.length) return row(null)
  return <RowMenus label={`Actions for ${who}`} entries={entries} dialogs={dialogs} row={row} />
}

function InvitationsTable({
  team,
  invitations,
  emails,
  me,
}: {
  team: Team
  invitations: TeamInvitation[]
  emails: Map<string, string>
  me: Me
}) {
  const refresh = useRefreshTeam(team.team_id)
  const revoke = useMutation({
    mutationFn: (id: string) => cancelInvitation(team, id),
    onSuccess: refresh,
    onError: (error) => errorToast("The invitation wasn’t revoked", error),
  })
  const resend = useMutation({
    mutationFn: (id: string) => resendInvitation(team, id),
    onSuccess: refresh,
    onError: (error) => errorToast("The invitation wasn’t sent again", error),
  })
  const mailOff = useQuery(clientConfigQuery).data?.mail_enabled === false
  return (
    <table className="w-full table-fixed text-sm">
      <colgroup>
        <col />
        <col className="hidden w-28 sm:table-column" />
        <col className="hidden w-28 md:table-column" />
        <col className="hidden w-28 md:table-column" />
        <col className="w-40" />
      </colgroup>
      <thead className="border-b border-divider text-left text-xs text-muted-foreground">
        <tr className="[&>th]:h-9 [&>th]:px-3 [&>th]:font-normal">
          <th>Email</th>
          <th className="hidden sm:table-cell">Role</th>
          <th className="hidden md:table-cell">Invited by</th>
          <th className="hidden md:table-cell">Expires</th>
          <th aria-label="Actions" />
        </tr>
      </thead>
      <tbody className="divide-y divide-divider">
        {invitations.map((invitation) => {
          const by =
            invitation.created_by === me.id
              ? "You"
              : (invitation.created_by_email ?? emails.get(invitation.created_by) ?? "—")
          return (
            <tr key={invitation.invitation_id} className="hover:bg-surface [&>td]:h-14 [&>td]:px-3 [&>td]:py-2">
              <td>
                <Person email={invitation.email} />
                <span className="block text-xs text-muted-foreground sm:hidden">
                  {roleLabels[invitation.role] ?? invitation.role}
                </span>
                {teamLive.mail && <Delivery invitation={invitation} />}
              </td>
              <td className="hidden text-muted-foreground sm:table-cell">
                {roleLabels[invitation.role] ?? invitation.role}
              </td>
              <td className="hidden truncate text-muted-foreground md:table-cell">{by}</td>
              <td className="hidden text-muted-foreground md:table-cell">
                <Time iso={invitation.expires_at} relative />
              </td>
              <td className="text-right">
                <Button
                  variant="ghost"
                  disabled={!teamLive.mail || mailOff || resend.isPending}
                  title={
                    mailOff
                      ? "This server sends no email. Send them the link yourself."
                      : teamLive.mail
                        ? "Send the email again; the invitation gets 30 more days"
                        : notLiveTitle
                  }
                  onClick={() => resend.mutate(invitation.invitation_id)}
                >
                  Resend
                </Button>
                <Button
                  variant="ghost"
                  disabled={revoke.isPending}
                  onClick={() => revoke.mutate(invitation.invitation_id)}
                >
                  Revoke
                </Button>
              </td>
            </tr>
          )
        })}
      </tbody>
      {invitations.length === 0 && (
        <caption className="caption-bottom py-12 text-sm text-muted-foreground">No pending invitations</caption>
      )}
    </table>
  )
}

const deliveryLabels = {
  queued: "Sending email…",
  sent: "Email sent",
  failed: "Email failed, resend it",
  unconfigured: "No email here, copy the link for them",
} as const

/** Whether the invitation email went out, under the address (Resend via the server's outbox). */
function Delivery({ invitation }: { invitation: TeamInvitation }) {
  if (!invitation.delivery_state) return null
  return (
    <span
      className={cn(
        "block text-xs sm:pl-11",
        invitation.delivery_state === "failed" ? "text-destructive" : "text-muted-foreground",
      )}
    >
      {invitation.delivery_state === "unconfigured" ? (
        <CopyText value={teamPageLink()}>{deliveryLabels.unconfigured}</CopyText>
      ) : (
        deliveryLabels[invitation.delivery_state]
      )}
      {invitation.delivery_state === "sent" && invitation.last_sent_at && (
        <>
          {" "}
          <Time iso={invitation.last_sent_at} relative />
        </>
      )}
    </span>
  )
}

/**
 * Machines that asked to join the team: owners and admins accept or decline them; a member sees
 * where their own stand and can withdraw them.
 */
function MachineRequests({ team, admin, me }: { team: Team; admin: boolean; me: Me | undefined }) {
  const refresh = useRefreshTeam(team.team_id)
  const queryClient = useQueryClient()
  const answer = useMutation({
    mutationFn: ({ machineId, action }: { machineId: string; action: "approve" | "decline" | "unshare" }) =>
      changeTeamMachine(team, machineId, action),
    onSuccess: async () => {
      await refresh()
      await queryClient.invalidateQueries({ queryKey: ["machines"] })
    },
  })
  const requests = team.machine_requests ?? []
  if (!requests.length) return null
  return (
    <Section title="Machines waiting">
      <ul className="flex flex-col divide-y divide-divider border-b border-divider">
        {requests.map((request) => {
          const mine = request.requested_by === me?.id
          return (
            <li key={request.machine_id} className="flex min-h-12 flex-wrap items-center gap-3 py-2 text-sm">
              <span className="min-w-0 flex-1">
                <span className="font-medium">{request.alias}</span>
                <span className="text-muted-foreground">
                  {request.state === "declined"
                    ? mine
                      ? " was declined by an owner or admin"
                      : " was declined"
                    : mine
                      ? " is waiting for an owner or admin"
                      : " asked to join"}
                </span>
              </span>
              {admin && request.state === "pending" && (
                <>
                  <Button
                    variant="outline"
                    disabled={answer.isPending}
                    onClick={() => answer.mutate({ machineId: request.machine_id, action: "decline" })}
                  >
                    Decline
                  </Button>
                  <Button
                    disabled={answer.isPending}
                    onClick={() => answer.mutate({ machineId: request.machine_id, action: "approve" })}
                  >
                    Accept
                  </Button>
                </>
              )}
              {mine && (
                <Button
                  variant="outline"
                  disabled={answer.isPending}
                  onClick={() => answer.mutate({ machineId: request.machine_id, action: "unshare" })}
                >
                  Withdraw
                </Button>
              )}
            </li>
          )
        })}
      </ul>
      {answer.isError && (
        <p className="py-2 text-sm text-destructive">
          <ErrorMessage error={answer.error} />
        </p>
      )}
    </Section>
  )
}

function TeamSettings({ team, owner }: { team: Team; owner: boolean }) {
  const refresh = useRefreshTeam(team.team_id)
  const queryClient = useQueryClient()
  const [name, setName] = useShellState("team/team-members.tsx:name", team.display_name || team.team_id)
  const rename = useMutation({
    mutationFn: () => teamAction(team, "rename", { name: name.trim() }),
    onSuccess: async () => {
      await refresh()
      await queryClient.invalidateQueries({ queryKey: workspacesQuery.queryKey })
    },
  })
  const changed = name.trim() !== (team.display_name || team.team_id)
  const privateAccess = useMutation({
    mutationFn: (on: boolean) => teamAction(team, "private_access", { allow_private_access: on }),
    onSuccess: async () => {
      await refresh()
      await queryClient.invalidateQueries({ queryKey: workspacesQuery.queryKey })
    },
  })
  const approval = useMutation({
    mutationFn: (on: boolean) => teamAction(team, "machine_approval", { approve_new_machines: on }),
    onSuccess: async () => {
      await refresh()
      await queryClient.invalidateQueries({ queryKey: workspacesQuery.queryKey })
    },
  })
  return (
    <Section title="Settings">
      <SettingRow
        label="Approve new machines"
        htmlFor="team-approval"
        description="Machines added by members wait for an owner or admin to accept them."
      >
        <Switch
          id="team-approval"
          checked={team.approve_new_machines ?? true}
          disabled={approval.isPending}
          onCheckedChange={(on) => approval.mutate(on)}
          aria-label="Approve new machines"
        />
      </SettingRow>
      {approval.isError && (
        <p className="py-2 text-sm text-destructive">
          <ErrorMessage error={approval.error} />
        </p>
      )}
      <SettingRow
        label="Allow private access"
        htmlFor="team-private-access"
        description="Members can reach ports on the team’s shared machines over the private network."
      >
        <Switch
          id="team-private-access"
          checked={team.allow_private_access ?? false}
          disabled={privateAccess.isPending}
          onCheckedChange={(on) => privateAccess.mutate(on)}
          aria-label="Allow private access"
        />
      </SettingRow>
      {privateAccess.isError && (
        <p className="py-2 text-sm text-destructive">
          <ErrorMessage error={privateAccess.error} />
        </p>
      )}
      {owner && (
        <SettingRow label="Team name" htmlFor="team-name">
          <form
            className="flex items-center gap-2"
            onSubmit={(event) => {
              event.preventDefault()
              if (changed && name.trim()) rename.mutate()
            }}
            title={teamLive.rename ? undefined : notLiveTitle}
          >
            <Input
              id="team-name"
              className="w-40 sm:w-56"
              value={name}
              disabled={!teamLive.rename}
              onChange={(event) => setName(event.target.value)}
            />
            <Button type="submit" variant="outline" disabled={!teamLive.rename || !changed || rename.isPending}>
              Save
            </Button>
          </form>
        </SettingRow>
      )}
      <SettingRow label="Team ID">
        <span className="flex items-center gap-1 font-mono text-code">
          {team.team_id}
          <CopyButton value={team.team_id} label="Copy team ID" />
        </span>
      </SettingRow>
      {rename.isError && (
        <p className="py-2 text-sm text-destructive">
          <ErrorMessage error={rename.error} />
        </p>
      )}
    </Section>
  )
}

function LeaveDialog({ team, onClose }: { team: Team; onClose: () => void }) {
  const queryClient = useQueryClient()
  return (
    <ConfirmAction
      open
      onOpenChange={(open) => !open && onClose()}
      title={`Leave ${team.display_name || team.team_id}?`}
      description="You lose access to the team’s machines, ENV and config. You’ll need a new invitation to return."
      action="Leave team"
      pending="Leaving…"
      mutation={{
        mutationFn: () => teamAction(team, "leave"),
        onSuccess: async () => {
          setWorkspace("personal")
          await queryClient.invalidateQueries({ queryKey: workspacesQuery.queryKey })
        },
      }}
    />
  )
}

/** Owners delete (billing must be cancelled first); everyone else leaves. DESIGN.md: Danger zone. */
function DangerZone({ team, owner }: { team: Team; owner: boolean }) {
  const queryClient = useQueryClient()
  const workspace = useWorkspace()
  const [open, setOpen] = useState(false)
  return (
    <DangerZonePanel
      title={owner ? "Delete team" : "Leave team"}
      description={
        owner
          ? "Members lose access, team ENV and config are deleted, and machines return to their owners. Cancel the plan in Billing first."
          : "You lose access to the team’s machines, environment and config."
      }
      action={owner ? "Delete team" : "Leave team"}
      onAction={() => setOpen(true)}
    >
      {open && !owner && <LeaveDialog team={team} onClose={() => setOpen(false)} />}
      {owner && (
        <ConfirmAction
          open={open}
          onOpenChange={setOpen}
          title={`Delete ${team.display_name || team.team_id}?`}
          description="This can’t be undone."
          action="Delete team"
          pending="Deleting…"
          confirmName={team.team_id}
          mutation={{
            mutationFn: () => teamAction(team, "delete", { confirmation: team.team_id }),
            onSuccess: async () => {
              if (workspace?.id === team.team_id) setWorkspace("personal")
              await queryClient.invalidateQueries({ queryKey: workspacesQuery.queryKey })
            },
          }}
        />
      )}
    </DangerZonePanel>
  )
}
