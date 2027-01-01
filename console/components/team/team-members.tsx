"use client"

import { Email } from "@/components/email"
import { StatusDot, WithDot } from "@/components/status-dot"
import { HoverTip } from "@/components/hover-tip"
import {
  PlusIcon,
  CaretDownIcon,
  CopyIcon,
  CrownSimpleIcon,
  DotsThreeVerticalIcon,
  SignOutIcon,
  UserMinusIcon,
} from "@phosphor-icons/react"
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query"
import Link from "next/link"
import { useSearchParams } from "next/navigation"
import { useState } from "react"
import { toast } from "sonner"
import { useFeature } from "@/lib/features"
import { useCount } from "@/lib/last-count"
import { GitHubTokensLink } from "@/components/github/github-token"
import { teamRepositoriesQuery } from "@/lib/config-sync"
import {
  clientConfigQuery,
  meQuery,
  useApiQuery,
  useWorkspace,
  workspacesQuery,
  type Me,
  type Workspace,
} from "@/lib/api"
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
import { copyText } from "@/lib/clipboard"
import { CopyButton } from "@/components/copy-button"
import { InvitationLinks, InviteDialog } from "@/components/team/invite-dialog"
import { SecuritySkeleton, TeamSecurity } from "@/components/team/team-security"
import { TeamStorage } from "@/components/team/team-storage"
import { RowMenus, type Entry } from "@/components/row-menus"
import { ConfirmAction, ListToolbar } from "@/components/list-toolbar"
import { DangerButton } from "@/components/danger-button"
import { PageTabs, tabPanelProps } from "@/components/page-tabs"
import { Time } from "@/components/time"
import { MachineAccess } from "@/components/team/machine-access"
import { DangerRow, DangerZone as DangerZonePanel, Section } from "@/components/section"
import { Avatar, AvatarFallback } from "@/components/ui/avatar"
import { Badge } from "@/components/ui/badge"
import { LoadError } from "@/components/load-error"
import { Button } from "@/components/button"
import { TitleInPlace } from "@/components/in-place"
import { KeptPart, KeptWidth } from "@/components/kept"
import { TextSkeleton } from "@/components/skeletons"
import {
  DropdownMenu,
  DropdownMenuContent,
  DropdownMenuItem,
  DropdownMenuRadioGroup,
  DropdownMenuRadioItem,
  DropdownMenuTrigger,
} from "@/components/dropdown-menu"
import { ErrorMessage, errorToast } from "@/components/error-reference"
import { useShellState } from "@/lib/use-shell-state"
import { cn } from "@/lib/utils"
import { PageTitle } from "@/components/page-main"
import { Table, type Column } from "@/components/data-table"

/**
 * Who can do what, from the server's rules (teams/service.go Mutate). A member
 * managed by the company directory is removed only there, and can always leave; a role that a group gives changes only there.
 */
function permissions(actor: TeamRole, target: TeamMember, you: boolean, sells: boolean) {
  const owner = actor === "owner"
  const managed = Boolean(target.directory_managed)
  const roles = you || target.directory_role ? [] : assignableRoles(actor, target.role, sells)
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

export const teamTabOf = (tab: string | null): TeamTab => (tab === "security" || tab === "storage" ? tab : "members")

export function TeamManage({ workspace }: { workspace: Workspace }) {
  const team = useApiQuery(teamQuery(workspace.id))
  useRole(workspace) // for TeamSkeleton the next time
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
  const tab = teamTabOf(tabParam)

  const seated = useCount("seated", billing.data && Number(Boolean(billing.data.seats_bought))) > 0
  if (team.isPending || me.isPending) return <TeamSkeleton id={workspace.id} workspace={workspace} tab={tab} />
  if (team.isError) return <LoadError what="the team" error={team.error} retry={() => team.refetch()} />
  if (!me.data) return null

  const emails = memberEmails(team.data, invitations.data)
  emails.set(me.data.id, me.data.email)
  const names = memberNames(team.data, me.data?.id)
  const actor = (team.data.members.find((m) => m.account_id === me.data!.id)?.role ?? "member") as TeamRole
  // Members and settings are managed by the owner and admins; billing admins and auditors only see them.
  const admin = actor === "owner" || actor === "admin"
  const canManageBilling = billing.data?.can_manage ?? (actor === "owner" || actor === "billing")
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
  const name = team.data.display_name || team.data.team_id
  const tabs = teamTabs(actor, sso)
  const shows = (id: TeamTab) => tab === id && tabs.includes(id)

  return (
    <div className="flex flex-col gap-10">
      <header className="flex flex-wrap items-center gap-3">
        <TeamAvatar name={name} />
        <div className="flex min-w-0 flex-1 basis-44 flex-col">
          <TeamTitle team={team.data} canRename={admin && teamLive.rename} />
          <p className="flex min-w-0 items-center gap-x-1.5 text-xs whitespace-nowrap text-muted-foreground">
            <span className="truncate">
              {roleLabels[actor]} ·{" "}
              <KeptWidth name="people">
                {members.length} {members.length === 1 ? "member" : "members"}
              </KeptWidth>
            </span>
            {seats ? (
              <span className="max-sm:hidden">
                <KeptWidth name="seats">
                  ·{" "}
                  <Link href="/billing" className="hover:text-foreground hover:underline">
                    {seatsUsedLabel(usedSeats, seats)}
                  </Link>
                </KeptWidth>
              </span>
            ) : (
              seated && <KeptWidth name="seats" className="h-2.5 max-sm:hidden" />
            )}
            <TeamIdLine id={team.data.team_id} />
          </p>
        </div>
        <div className="flex items-center gap-3">
          {admin && (
            <Button size="lg" disabled={team.data.suspended} onClick={() => setInviting(true)}>
              <PlusIcon data-icon="inline-start" />
              Invite members
            </Button>
          )}
          <TeamIdMenu id={team.data.team_id} />
        </div>
      </header>

      {team.data.suspended && <SuspendedNotice />}

      <TeamTabs team={team.data.team_id} role={actor} tab={tab} />
      {shows("security") ? (
        <TeamSecurity team={team.data} names={names} canManageBilling={canManageBilling} />
      ) : shows("storage") ? (
        <TeamStorage team={team.data.team_id} admin={admin} canManageBilling={canManageBilling} />
      ) : (
        <>
          <KeptPart name="machines-waiting">
            <MachineRequests team={team.data} admin={admin} me={me.data} />
          </KeptPart>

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
        workspace={workspace}
        team={team.data}
        owner={actor === "owner"}
        billing={billing.data}
        open={inviting}
        onOpenChange={setInviting}
      />
    </div>
  )
}

/** The team's name; an owner or admin edits it in place. */
function TeamTitle({ team, canRename }: { team: Team; canRename: boolean }) {
  const refresh = useRefreshTeam(team.team_id)
  const queryClient = useQueryClient()
  return (
    <TitleInPlace
      name={team.display_name || team.team_id}
      canEdit={canRename}
      save={async (name) => {
        await teamAction(team, "rename", { name })
        await refresh()
        await queryClient.invalidateQueries({ queryKey: workspacesQuery.queryKey })
      }}
    />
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
      <DropdownMenuTrigger
        render={<Button variant="ghost" size="icon-lg" aria-label="Team menu" className="-ml-2 lg:hidden" />}
      >
        <DotsThreeVerticalIcon weight="bold" className="size-4" />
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
function SuspendedNotice() {
  const email = useApiQuery(clientConfigQuery).data?.support_email
  return (
    <div className="rounded-lg bg-destructive/5 px-4 py-3 text-sm text-destructive dark:bg-destructive/10">
      This team is suspended. Contact{" "}
      {email ? (
        <a className="underline underline-offset-4" href={`mailto:${email}`}>
          support
        </a>
      ) : (
        "support"
      )}
      .
    </div>
  )
}

/** The team's name, your role and its tabs, which the workspace already says, over placeholders for the rest. */
const roles = Object.keys(roleLabels) as TeamRole[]
const useRole = (workspace?: Workspace) =>
  roles[useCount("role", workspace && roles.indexOf(workspace.role as TeamRole), roles.indexOf("member"))]

/** The team's page before its data; `workspace` once the list of workspaces has it, your role is the last one until then. */
export function TeamSkeleton({ id, workspace, tab }: { id: string; workspace?: Workspace; tab: TeamTab }) {
  const role = useRole(workspace)
  const admin = role === "owner" || role === "admin"
  const seated = useCount("seated", undefined) > 0
  return (
    <div className="flex flex-col gap-10">
      <header className="flex flex-wrap items-center gap-3">
        <TeamAvatar name={workspace?.name ?? ""} />
        <div className="flex min-w-0 flex-1 basis-44 flex-col">
          <div className={cn("flex items-center", admin && teamLive.rename && "min-h-8")}>
            {workspace ? <PageTitle>{workspace.name}</PageTitle> : <TextSkeleton line="text-2xl" className="w-32" />}
          </div>
          <div className="flex items-center gap-x-1.5 text-xs whitespace-nowrap text-muted-foreground">
            <span className="flex items-center">
              <span className="whitespace-pre">{roleLabels[role]} · </span>
              <KeptWidth name="people" className="h-2.5 w-16" />
            </span>
            {seated && <KeptWidth name="seats" className="h-2.5 max-sm:hidden" />}
            <TeamIdLine id={id} />
          </div>
        </div>
        <div className="flex items-center gap-3">
          {admin && (
            <Button size="lg" disabled aria-hidden>
              <PlusIcon data-icon="inline-start" />
              Invite members
            </Button>
          )}
          <TeamIdMenu id={id} />
        </div>
      </header>
      <TeamTabs team={id} role={role} tab={tab} />
      {tab === "members" ? (
        <>
          <KeptPart name="machines-waiting" />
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
              <Table items={undefined} columns={memberColumns} rowKey={memberKey} menu={memberMenu} placeholders={4} />
            </div>
          </section>
        </>
      ) : tab === "storage" ? (
        <TeamStorage team={id} admin={admin} canManageBilling={admin} />
      ) : (
        <SecuritySkeleton />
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

function Person({ email, name, you, dot }: { email?: string; name?: string; you?: boolean; dot?: React.ReactNode }) {
  // The viewer's own address follows "Hide my email"; other people's show.
  const hidden = useApiQuery(meQuery).data?.hide_email !== false
  const label = name || (you && email ? <Email value={email} /> : email) || "Pending sign-in"
  return (
    <div className="flex min-w-0 items-center gap-3" title={you ? undefined : email}>
      <Avatar className="size-8 max-sm:hidden">
        <AvatarFallback className="bg-muted text-xs font-medium">
          {(name || (you && hidden ? "" : email) || "?").slice(0, 2).toUpperCase()}
        </AvatarFallback>
      </Avatar>
      <span className="flex min-w-0 items-center gap-2 font-medium">
        <WithDot dot={dot}>
          <span className="truncate">{label}</span>
        </WithDot>
        {you && (
          <Badge variant="secondary" className="trim-cap">
            You
          </Badge>
        )}
      </span>
    </div>
  )
}

type Member = { team: Team; member: TeamMember; email?: string; you: boolean; actor: TeamRole }

const memberKey = ({ member }: Member) => member.account_id
const memberMenu = (row: Member, draw: (menu?: React.ReactNode) => React.ReactElement) => (
  <MemberMenu {...row} row={draw} />
)

/** The members table's columns, the same while it loads. */
const memberColumns: Column<Member>[] = [
  {
    header: "Member",
    bar: "w-32",
    cell: ({ member, email, you }) => <Person email={email} name={member.display_name} you={you} />,
  },
  {
    header: "Email",
    className: "hidden w-[36%] lg:table-cell",
    bar: "w-40",
    cell: ({ member, email, you }) => (member.display_name ? you && email ? <Email value={email} /> : email : ""),
  },
  { header: "Role", className: "w-32 sm:w-36 xl:w-[16%]", bar: "w-16", cell: (row) => <MemberRole {...row} /> },
  {
    header: "Joined",
    className: "hidden w-36 md:table-cell xl:w-[16%]",
    bar: "w-20",
    cell: ({ member }) => (member.joined_at ? <Time iso={member.joined_at} relative /> : "—"),
  },
]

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
    <Table
      items={members.map((member) => ({
        team,
        member,
        email: emails.get(member.account_id),
        you: member.account_id === me.id,
        actor,
      }))}
      columns={memberColumns}
      rowKey={memberKey}
      menu={memberMenu}
      empty="No members match"
    />
  )
}

/** The role, which who may change it picks from a menu. */
function MemberRole({ team, member, you, actor }: Member) {
  const refresh = useRefreshTeam(team.team_id)
  const can = permissions(actor, member, you, useFeature("billing"))
  const role = useMutation({
    mutationFn: (next: string) => teamAction(team, "role", { account_id: member.account_id, role: next }),
    onSuccess: refresh,
  })
  return (
    <>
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
      {member.directory_role && (
        <Badge
          variant="outline"
          className="mt-1 flex font-normal text-muted-foreground"
          title="The role comes from your company directory"
        >
          Directory
        </Badge>
      )}
      {role.isError && (
        <span className="block text-xs whitespace-normal text-destructive" data-sentence>
          <ErrorMessage error={role.error} />
        </span>
      )}
    </>
  )
}

function MemberMenu({
  team,
  member,
  email,
  you,
  actor,
  row,
}: Member & { row: (menu?: React.ReactNode) => React.ReactElement }) {
  const [confirm, setConfirm] = useShellState<"remove" | "transfer" | "leave" | null>(
    `team/team-members.tsx:confirm:${member.account_id}`,
    null,
  )
  const refresh = useRefreshTeam(team.team_id)
  const sells = useFeature("billing")
  const synced = [useFeature("github"), useFeature("github_token")].some(Boolean)
  const repositories = useApiQuery({ ...teamRepositoriesQuery(team.team_id), enabled: confirm === "remove" && synced })
  // The keys GitHub ends only when they are deleted there.
  const keyed = repositories.data?.items.filter((each) => each.access_token) ?? []
  const can = permissions(actor, member, you, sells)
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
        description={
          <>
            {`${who} loses access to the team’s machines, environment and config now.${sells ? " The seat stays in the plan until its end date and can be reused." : ""}`}
            {keyed.length > 0 && (
              <>
                {" "}
                Their computer has the key to {keyed.map((each) => each.display_name).join(", ")}. You can{" "}
                <GitHubTokensLink repository={keyed[0]}>replace it</GitHubTokensLink> on GitHub.
              </>
            )}
          </>
        }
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
  if (!entries.length) return row()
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
  const [revoking, setRevoking] = useState<string>()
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
      <Table
        items={invitations}
        rowKey={(invitation) => invitation.invitation_id}
        empty="No pending invitations"
        columns={[
          {
            header: "Email",
            cell: (invitation) => (
              <div className="flex min-w-0 items-center gap-2">
                <Person email={invitation.email} dot={teamLive.mail && <Delivery invitation={invitation} />} />
                {teamLive.mail && invitation.delivery_state === "failed" && (
                  <span className="shrink-0 text-destructive max-lg:hidden">{deliveryLabels.failed}</span>
                )}
              </div>
            ),
          },
          {
            header: "Role",
            className: "hidden w-28 sm:table-cell xl:w-[14%]",
            cell: (invitation) => roleLabels[invitation.role] ?? invitation.role,
          },
          {
            header: "Invited by",
            className: "hidden w-28 md:table-cell xl:w-[18%]",
            cell: (invitation) =>
              invitation.from_directory
                ? "Company directory"
                : invitation.created_by === me.id
                  ? "You"
                  : (names.get(invitation.created_by) ?? invitation.created_by_email ?? "—"),
          },
          {
            header: "Expires",
            className: "hidden w-28 md:table-cell xl:w-[16%]",
            cell: (invitation) => <Time iso={invitation.expires_at} relative />,
          },
          {
            header: "Actions",
            head: null,
            className: "w-40 text-right sm:w-44 xl:w-[22%]",
            cellClassName: "whitespace-normal text-foreground max-sm:px-0",
            cell: (invitation) => (
              <div className="flex justify-end gap-2">
                <Button
                  variant="outline"
                  disabled={!teamLive.mail || resend.isPending}
                  title={
                    !teamLive.mail
                      ? notLiveTitle
                      : mailOff
                        ? "The old link stops working; the invitation gets 30 more days"
                        : "Send the email again; the invitation gets 30 more days"
                  }
                  onClick={() => resend.mutate(invitation.invitation_id)}
                >
                  {mailOff ? "New link" : "Resend"}
                </Button>
                <DangerButton disabled={revoke.isPending} onClick={() => setRevoking(invitation.invitation_id)}>
                  Revoke
                </DangerButton>
              </div>
            ),
          },
        ]}
      />
      {link && <InvitationLinks made={[link]} onDone={() => setLink(undefined)} />}
      <ConfirmAction
        open={revoking !== undefined}
        onOpenChange={(open) => !open && setRevoking(undefined)}
        title="Revoke this invitation?"
        description="Its link stops working."
        action="Revoke"
        pending="Revoking…"
        mutation={{
          mutationFn: () => cancelInvitation(team, revoking!),
          onSuccess: refresh,
        }}
      />
    </>
  )
}

const deliveryLabels = {
  queued: "Sending email…",
  sent: "Email sent",
  failed: "Email failed, resend it",
  unconfigured: "Not emailed",
} as const

/** Whether the invitation email went out: a dot behind the address (Resend via the server's outbox). */
function Delivery({ invitation }: { invitation: TeamInvitation }) {
  const { delivery_state: state, last_sent_at: at } = invitation
  if (!state) return null
  return (
    <HoverTip
      label={deliveryLabels[state]}
      content={<StatusDot online={state === "sent"} warn={state === "queued"} bad={state === "failed"} />}
    >
      {deliveryLabels[state]}
      {state === "sent" && at && <Time iso={at} relative />}
    </HoverTip>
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
                    variant="outline"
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
          team.suspended
            ? owner
              ? "Only support can delete a suspended team. If you are its only member, it also goes when you delete your account."
              : "Nobody can leave a suspended team. Contact support."
            : owner
              ? "Members lose access, team ENV and config are deleted, and machines return to their owners." +
                (sells ? " Cancel the plan in Billing first." : "")
              : "You lose access to the team’s machines, environment and config."
        }
        action={owner ? "Delete team" : "Leave team"}
        disabled={team.suspended}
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
