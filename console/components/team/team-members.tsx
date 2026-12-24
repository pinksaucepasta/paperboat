"use client"

import { CaretDownIcon, CopyIcon, CrownSimpleIcon, DotsThreeVerticalIcon, SignOutIcon, UserMinusIcon, WarningCircleIcon } from "@phosphor-icons/react"
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query"
import Link from "next/link"
import { useSearchParams } from "next/navigation"
import { useState } from "react"
import { toast } from "sonner"
import { useFeature } from "@/lib/features"
import { clientConfigQuery, meQuery, useApiQuery, useWorkspace, workspacesQuery, type Me, type Workspace } from "@/lib/api"
import { billingKey, useBilling, notLiveTitle, seatsUsedLabel } from "@/lib/billing"
import {
  changeTeamMachine,
  assignableRoles,
  cancelInvitation,
  resendInvitation,
  memberEmails,
  memberNames,
  roleDescriptions,
  roleLabels,
  roleOrder,
  teamAction,
  teamInvitationsQuery,
  teamLive,
  teamQuery,
  type Team,
  type TeamInvitation,
  type TeamMember,
  type TeamRole,
} from "@/lib/teams"
import { setWorkspace } from "@/lib/workspace"
import { cn } from "@/lib/utils"
import { copyText } from "@/lib/clipboard"
import { CopyButton } from "@/components/copy-button"
import { InvitationLinks, InviteDialog } from "@/components/team/invite-dialog"
import { TeamSecurity } from "@/components/team/team-security"
import { TeamStorage } from "@/components/team/team-storage"
import { RowMenus, type Entry } from "@/components/row-menus"
import { ConfirmAction, ListToolbar } from "@/components/list-toolbar"
import { PageTabs, tabPanelProps } from "@/components/page-tabs"
import { Time } from "@/components/time"
import { MachineAccess } from "@/components/team/machine-access"
import { DangerRow, DangerZone as DangerZonePanel, Section } from "@/components/section"
import { Avatar, AvatarFallback } from "@/components/ui/avatar"
import { Badge } from "@/components/ui/badge"
import { LoadError } from "@/components/load-error"
import { Button } from "@/components/button"
import { Input } from "@/components/input"
import { EditPencil, InPlaceButtons, inPlaceInput } from "@/components/in-place"
import { Skeleton } from "@/components/ui/skeleton"
import { ListSkeleton, TableRowsSkeleton } from "@/components/skeletons"
import {
  DropdownMenu,
  DropdownMenuContent,
  DropdownMenuItem,
  DropdownMenuRadioGroup,
  DropdownMenuRadioItem,
  DropdownMenuTrigger,
} from "@/components/ui/dropdown-menu"
import { ErrorMessage, errorToast } from "@/components/error-reference"
import { useShellState } from "@/lib/use-shell-state"
import { ListHead, ListRow, ListTable } from "@/components/list-table"
import { PageTitle } from "@/components/page-main"

/**
 * Who can do what, from the server's rules (teams/service.go Mutate, teams-business.md). A member
 * managed by the company directory changes role only through the directory, and can always leave.
 */
function permissions(actor: TeamRole, target: TeamMember, you: boolean, sells: boolean) {
  const owner = actor === "owner"
  const managed = Boolean(target.directory_managed)
  const roles = you || managed ? [] : assignableRoles(actor, target.role, sells)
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

type TeamTab = "members" | "security" | "storage"
const tabTitles = { members: "Members", security: "Security", storage: "Storage" }

/** The tabs a role sees. Security (SSO, directory) is for the owner, admins and auditors; the bucket for owner and admins. */
function teamTabs(role: TeamRole, sso: boolean): TeamTab[] {
  const security: TeamTab[] = teamLive.security && sso ? ["security"] : []
  if (role === "owner" || role === "admin") return ["members", ...security, "storage"]
  if (role === "auditor") return ["members", ...security]
  return ["members"]
}

function TeamTabs({ team, role, tab }: { team: string; role: TeamRole; tab: TeamTab }) {
  const tabs = teamTabs(role, useFeature("team_sso"))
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
  const billing = useBilling(workspace)
  const me = useApiQuery(meQuery)
  const sso = useFeature("team_sso")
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
  const tab = tabParam === "security" || tabParam === "storage" ? tabParam : "members"

  if (team.isPending || me.isPending) return <TeamSkeleton workspace={workspace} tab={tab} />
  if (team.isError) return <LoadError what="the team" error={team.error} retry={() => team.refetch()} />
  if (!me.data) return null

  const emails = memberEmails(team.data, invitations.data)
  emails.set(me.data.id, me.data.email)
  const names = memberNames(team.data)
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
  const tabs = teamTabs(actor, sso)
  const shows = (id: TeamTab) => tab === id && tabs.includes(id)

  return (
    <div className="flex flex-col gap-10">
      <header className="flex items-center gap-3">
        <TeamAvatar name={name} />
        <div className="flex min-w-0 flex-1 flex-col">
          <TeamTitle team={team.data} canRename={admin && teamLive.rename} />
          <p className="flex min-w-0 items-center gap-x-1.5 text-xs whitespace-nowrap text-muted-foreground">
            <span className="truncate">
              {roleLabels[actor]} · {members.length} {members.length === 1 ? "member" : "members"}
            </span>
            {seats ? (
              <span className="max-sm:hidden">
                ·{" "}
                <Link href="/billing" className="hover:text-foreground hover:underline">
                  {seatsUsedLabel(usedSeats, seats)}
                </Link>
              </span>
            ) : null}
            <TeamIdLine id={team.data.team_id} />
          </p>
        </div>
        {admin && (
          <Button disabled={team.data.suspended} onClick={() => setInviting(true)}>
            Invite members
          </Button>
        )}
        <TeamIdMenu id={team.data.team_id} />
      </header>

      {team.data.suspended && <SuspendedNotice billing={actor === "owner" || actor === "billing"} />}

      <TeamTabs team={team.data.team_id} role={actor} tab={tab} />
      {shows("security") ? (
        <TeamSecurity team={team.data} names={names} />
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
                <InvitationsTable team={team.data} invitations={shownInvites} names={names} me={me.data} />
              )}
            </div>
          </section>

          <MachineAccess team={team.data} admin={admin} accountId={me.data.id} names={names} />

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

/** The team's name; an owner or admin edits it in place, like a machine's (machine-identity.tsx). */
function TeamTitle({ team, canRename }: { team: Team; canRename: boolean }) {
  const [editing, setEditing] = useShellState<boolean>("team/team-members.tsx:editing")
  if (editing && canRename) return <TeamTitleEditor team={team} onDone={() => setEditing(false)} />
  return (
    <div className="group/title flex min-w-0 items-center gap-1">
      <h1 className="min-w-0 font-heading text-2xl font-semibold tracking-tight wrap-anywhere">
        {team.display_name || team.team_id}
      </h1>
      {canRename && <EditPencil label="Edit name" returned={editing === false} onClick={() => setEditing(true)} />}
    </div>
  )
}

function TeamTitleEditor({ team, onDone }: { team: Team; onDone: () => void }) {
  const refresh = useRefreshTeam(team.team_id)
  const queryClient = useQueryClient()
  const current = team.display_name || team.team_id
  const [name, setName] = useShellState("team/team-members.tsx:name", current)
  const next = name.trim()
  const rename = useMutation({
    mutationFn: () => teamAction(team, "rename", { name: next }),
    onSuccess: async () => {
      await refresh()
      await queryClient.invalidateQueries({ queryKey: workspacesQuery.queryKey })
      onDone()
    },
  })
  return (
    <form
      className="flex min-w-0 flex-col gap-1"
      onSubmit={(event) => {
        event.preventDefault()
        if (next === current) onDone()
        else if (next) rename.mutate()
      }}
      onKeyDown={(event) => event.key === "Escape" && !rename.isPending && onDone()}
    >
      <div className="flex min-w-0 items-center gap-1">
        <Input
          autoFocus
          aria-label="Team name"
          value={name}
          onChange={(event) => setName(event.target.value)}
          size={Math.max(name.length, 4)}
          className={`${inPlaceInput} font-heading text-2xl font-semibold tracking-tight md:text-2xl`}
          autoComplete="off"
          spellCheck={false}
        />
        <InPlaceButtons pending={rename.isPending} invalid={!next} onCancel={onDone} />
      </div>
      {rename.isError && (
        <p className="text-xs text-destructive">
          <ErrorMessage error={rename.error} />
        </p>
      )}
    </form>
  )
}

/** The team's ID, for pb commands and the API: the end of the header's line, on a phone its menu. */
function TeamIdLine({ id }: { id: string }) {
  return (
    <span className="flex items-center gap-1 max-lg:hidden">
      · Team ID <span className="font-mono text-foreground">{id}</span>
      <CopyButton value={id} label="Copy team ID" />
    </span>
  )
}

function TeamIdMenu({ id }: { id: string }) {
  return (
    <DropdownMenu>
      <DropdownMenuTrigger render={<Button variant="ghost" size="icon-lg" aria-label="Team menu" className="-ml-2 lg:hidden" />}>
        <DotsThreeVerticalIcon />
      </DropdownMenuTrigger>
      <DropdownMenuContent align="end">
        <DropdownMenuItem onClick={async () => (await copyText(id)) && toast.success("Team ID copied")}>
          <CopyIcon />
          Copy team ID
        </DropdownMenuItem>
      </DropdownMenuContent>
    </DropdownMenu>
  )
}

/** A suspended team keeps its members but nothing else works (409 team_suspended on changes). */
function SuspendedNotice({ billing }: { billing: boolean }) {
  const sells = useFeature("billing")
  return (
    <div className="flex flex-wrap items-center justify-between gap-4 rounded-lg bg-destructive/5 px-4 py-3 text-sm dark:bg-destructive/10">
      <span className="text-destructive">
        This team is suspended: members, machines and sharing are paused until it is restored.
      </span>
      {!sells ? (
        <span className="text-muted-foreground">Ask your admin to restore it.</span>
      ) : billing ? (
        <Button nativeButton={false} render={<Link href="/billing" />}>
          Restore billing
        </Button>
      ) : (
        <span className="text-muted-foreground">Ask the team’s owner or a billing admin to restore it.</span>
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
      <header className="flex items-center gap-3">
        <TeamAvatar name={workspace.name} />
        <div className="flex min-w-0 flex-1 flex-col">
          <PageTitle>{workspace.name}</PageTitle>
          <p className="flex items-center gap-x-1.5 text-xs text-muted-foreground">
            {roleLabels[role]} · <Skeleton className="my-0.5 h-3 w-20" />
          </p>
        </div>
        {admin && (
          <Button tabIndex={-1} aria-hidden className="pointer-events-none">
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
            <ListTable>
              {membersHead}
              <tbody className="divide-y divide-divider">
                <TableRowsSkeleton
                  rows={4}
                  columns={[
                    { bar: "w-32" },
                    { className: "hidden lg:table-cell", bar: "w-40" },
                    { bar: "w-16" },
                    { className: "hidden md:table-cell", bar: "w-20" },
                    { empty: true },
                  ]}
                />
              </tbody>
            </ListTable>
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
    <div className="flex min-w-0 items-center gap-3" title={email}>
      <Avatar className="size-8 max-sm:hidden">
        <AvatarFallback className="bg-muted text-xs font-medium">
          {(name || email || "?").slice(0, 2).toUpperCase()}
        </AvatarFallback>
      </Avatar>
      <span className="flex min-w-0 items-center gap-2 font-medium">
        <span className="truncate">{label}</span>
        {you && (
          <Badge variant="secondary" className="trim-cap">
            You
          </Badge>
        )}
      </span>
    </div>
  )
}

/** The members table's columns, the same while it loads. */
const membersHead = (
  <>
      <colgroup>
        <col />
        <col className="hidden w-[34%] lg:table-column" />
        <col className="w-32 sm:w-36" />
        <col className="hidden w-36 md:table-column" />
        <col className="w-12" />
      </colgroup>
      <ListHead>
          <th>Member</th>
          <th className="hidden lg:table-cell">Email</th>
          <th>Role</th>
          <th className="hidden md:table-cell">Joined</th>
          <th aria-label="Actions" />
        </ListHead>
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
    <ListTable>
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
    </ListTable>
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
  const sells = useFeature("billing")
  const can = permissions(actor, member, you, sells)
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
        description={`${who} loses access to the team’s machines, environment and config now.${sells ? " The seat stays in the plan until its end date and can be reused." : ""}`}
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
        description={`${who} becomes owner with ${sells ? "billing and delete" : "delete"} rights. You become a member; only ${who} can give ownership back.`}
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
    <ListRow>
      <td>
        <Person email={email} name={member.display_name} you={you} />
      </td>
      <td className="hidden truncate text-muted-foreground lg:table-cell">{member.display_name ? email : ""}</td>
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
    </ListRow>
  )
  if (!entries.length) return row(null)
  return <RowMenus label={`Actions for ${who}`} entries={entries} dialogs={dialogs} row={row} />
}

function InvitationsTable({
  team,
  invitations,
  names,
  me,
}: {
  team: Team
  invitations: TeamInvitation[]
  names: Map<string, string>
  me: Me
}) {
  const refresh = useRefreshTeam(team.team_id)
  const mailOff = useQuery(clientConfigQuery).data?.features.includes("mail") === false
  const [link, setLink] = useState<{ email: string; url: string }>()
  const revoke = useMutation({
    mutationFn: (id: string) => cancelInvitation(team, id),
    onSuccess: refresh,
    onError: (error) => errorToast("The invitation wasn’t revoked", error),
  })
  const resend = useMutation({
    mutationFn: (id: string) => resendInvitation(team, id),
    onSuccess: async ({ email = "", url }) => {
      if (url) setLink({ email, url })
      await refresh()
    },
    onError: (error) => errorToast(mailOff ? "No new link was made" : "The invitation wasn’t sent again", error),
  })
  return (
    <>
      <ListTable>
        <colgroup>
          <col />
          <col className="hidden w-40 lg:table-column" />
          <col className="hidden w-28 sm:table-column" />
          <col className="hidden w-28 md:table-column" />
          <col className="hidden w-28 md:table-column" />
          <col className="w-40 sm:w-44" />
        </colgroup>
        <ListHead>
            <th>Email</th>
            <th className="hidden lg:table-cell">Delivery</th>
            <th className="hidden sm:table-cell">Role</th>
            <th className="hidden md:table-cell">Invited by</th>
            <th className="hidden md:table-cell">Expires</th>
            <th aria-label="Actions" />
          </ListHead>
        <tbody className="divide-y divide-divider">
          {invitations.map((invitation) => {
            const by =
              invitation.created_by === me.id
                ? "You"
                : (names.get(invitation.created_by) ?? invitation.created_by_email ?? "—")
            return (
              <tr key={invitation.invitation_id} className="hover:bg-surface [&>td]:h-14 [&>td]:px-3 [&>td]:py-2">
                <td>
                  <div className="flex min-w-0 items-center gap-2">
                    <Person email={invitation.email} />
                    {teamLive.mail && invitation.delivery_state === "failed" && (
                      <WarningCircleIcon className="size-4 shrink-0 text-destructive lg:hidden" role="img" aria-label={deliveryLabels.failed} />
                    )}
                  </div>
                </td>
                <td className="hidden text-muted-foreground lg:table-cell">
                  {teamLive.mail && <Delivery invitation={invitation} />}
                </td>
                <td className="hidden text-muted-foreground sm:table-cell">
                  {roleLabels[invitation.role] ?? invitation.role}
                </td>
                <td className="hidden truncate text-muted-foreground md:table-cell">{by}</td>
                <td className="hidden text-muted-foreground md:table-cell">
                  <Time iso={invitation.expires_at} relative />
                </td>
                <td className="text-right max-sm:px-0!">
                  <Button
                    variant="ghost"
                    disabled={!teamLive.mail || resend.isPending}
                    title={!teamLive.mail ? notLiveTitle : mailOff ? "The old link stops working; the invitation gets 30 more days" : "Send the email again; the invitation gets 30 more days"}
                    onClick={() => resend.mutate(invitation.invitation_id)}
                  >
                    {mailOff ? "New link" : "Resend"}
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
      </ListTable>
      {link && <InvitationLinks made={[link]} onDone={() => setLink(undefined)} />}
    </>
  )
}

const deliveryLabels = {
  queued: "Sending email…",
  sent: "Email sent",
  failed: "Email failed, resend it",
  unconfigured: "Not emailed",
} as const

/** Whether the invitation email went out, under the address (Resend via the server's outbox). */
function Delivery({ invitation }: { invitation: TeamInvitation }) {
  if (!invitation.delivery_state) return null
  return (
    <span
      className={cn(
        "block truncate",
        invitation.delivery_state === "failed" ? "text-destructive" : "text-muted-foreground",
      )}
    >
      {deliveryLabels[invitation.delivery_state]}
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
  const sells = useFeature("billing")
  const queryClient = useQueryClient()
  const workspace = useWorkspace()
  const [open, setOpen] = useState(false)
  return (
    <DangerZonePanel>
      <DangerRow
        title={owner ? "Delete team" : "Leave team"}
        description={
          owner
            ? "Members lose access, team ENV and config are deleted, and machines return to their owners." + (sells ? " Cancel the plan in Billing first." : "")
            : "You lose access to the team’s machines, environment and config."
        }
        action={owner ? "Delete team" : "Leave team"}
        onAction={() => setOpen(true)}
      />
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
