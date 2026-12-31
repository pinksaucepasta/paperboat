"use client"

import { useMutation, useQueries, useQueryClient } from "@tanstack/react-query"
import { useState } from "react"
import { toast } from "sonner"
import { BellEmpty, BellMenu } from "@/components/bell-menu"
import { ListPager } from "@/components/list-pager"
import { Time } from "@/components/time"
import { PageTabs, tabPanelProps } from "@/components/page-tabs"
import { Button } from "@/components/button"
import { AnnouncementLink } from "@/components/announcement-banner"
import { ApiError, useApiQuery, workspacesQuery } from "@/lib/api"
import { announcementsQuery, markNoticesRead, type AnnouncementNotice } from "@/lib/announcements"
import { answerPasskeyOffer, usePasskeyChange, usePasskeySupport, useVaultPasskeys } from "@/lib/envvault/passkeys"
import { AddPasskeyDialog } from "@/components/environment/env-passkeys"
import { useUnlocked } from "@/components/environment/env-gate"
import { answerTeamSyncRequest, teamRequestDetail, type ConfigTeamSyncRequest } from "@/lib/config-sync"
import { decideRequest, type InboxRequest } from "@/lib/files"
import { AcceptTeamSync, replacesSync } from "@/components/config/accept-team-sync"
import { RequestFileName } from "@/components/files/request-files"
import { formatBytes } from "@/lib/format"
import {
  answersMachines,
  machineRequestsOf,
  requestKinds,
  requestsPageSize,
  teamRequestsQuery,
  waitingConfigSyncQuery,
  waitingFilesQuery,
  waitingInvitationsQuery,
  type MachineRequest,
  type RequestKind,
} from "@/lib/requests"
import { answerInvitation, changeTeamMachine, roleLabels, type TeamInvitation } from "@/lib/teams"
import { useTrack } from "@/lib/analytics"
import { ErrorMessage } from "@/components/error-reference"
import { useFeature } from "@/lib/features"
import { useShellState } from "@/lib/use-shell-state"

/**
 * The header's bell: things waiting for you to accept or decline (files teammates want to send, team
 * invitations, machines members asked to add), one offer to unlock the vault with a passkey, and Paperboat's
 * announcements.
 */
export function RequestsMenu() {
  const files = useApiQuery(waitingFilesQuery(1))
  const invitations = useApiQuery(waitingInvitationsQuery(1))
  const teams = useApiQuery(workspacesQuery).data?.filter(answersMachines) ?? []
  const summaries = useQueries({ queries: teams.map((team) => teamRequestsQuery(team.id)) })
  const machines = machineRequestsOf(summaries.map((summary) => summary.data))
  const configSync = useApiQuery(waitingConfigSyncQuery).data?.items ?? []
  const announcements = useApiQuery(announcementsQuery).data
  // Once per account: while the vault is open, in a browser that says it can, until it is answered in any browser.
  const [adding, setAdding] = useState(false)
  const support = usePasskeySupport()
  // A server with its own accounts offers one at the sign-in, which then opens the vault too: never two offers.
  const own = useFeature("own_accounts")
  const offering = useUnlocked() && support === "yes" && !own
  const passkeys = useVaultPasskeys(offering).data
  const offered = offering && passkeys?.passkeys.length === 0 && !passkeys.offer_answered
  const counts: Record<RequestKind, number> = {
    files: files.data?.total ?? 0,
    invitations: invitations.data?.total ?? 0,
    machines: machines.length,
    passkey: offered ? 1 : 0,
    config_sync: configSync.length,
    announcements: announcements?.unread ?? 0,
  }
  const total =
    counts.files + counts.invitations + counts.machines + counts.config_sync + counts.passkey + counts.announcements
  return (
    <>
      <BellMenu label="Requests" total={total} waiting="waiting">
        <RequestList
          counts={counts}
          machines={machines}
          configSync={configSync}
          notices={announcements?.notices ?? []}
          addPasskey={() => setAdding(true)}
        />
      </BellMenu>
      {adding && <AddPasskeyDialog onClose={() => setAdding(false)} />}
    </>
  )
}

function RequestList({
  counts,
  machines,
  configSync,
  notices,
  addPasskey,
}: {
  counts: Record<RequestKind, number>
  machines: MachineRequest[]
  configSync: ConfigTeamSyncRequest[]
  notices: AnnouncementNotice[]
  addPasskey: () => void
}) {
  // Read announcements stay listed: only the unread count is a number to answer.
  const kinds = requestKinds.filter(
    (kind) => counts[kind.id] > 0 || (kind.id === "announcements" && notices.length > 0),
  )
  const [chosen, setChosen] = useShellState<RequestKind>("requests-menu.tsx:chosen")
  const [asked, setPage] = useShellState("requests-menu.tsx:asked", 1)
  const kind = kinds.find((entry) => entry.id === chosen)?.id ?? kinds[0]?.id
  if (!kind) {
    return <BellEmpty>Nothing waiting</BellEmpty>
  }
  // Answering the last row of the last page leaves that page empty: show the one before it.
  const page = Math.min(asked, Math.max(1, Math.ceil(counts[kind] / requestsPageSize)))
  return (
    <div className="flex flex-col gap-2">
      <PageTabs
        id="requests"
        label="Requests"
        tabs={kinds.map(({ id, label }) => ({ id, title: label, ...(counts[id] > 0 && { count: counts[id] }) }))}
        value={kind}
        onChange={(next) => {
          setChosen(next)
          setPage(1)
        }}
      />
      <div {...tabPanelProps(kind, "requests")} className="flex flex-col gap-2">
        {kind === "files" && <FileRequests total={counts.files} page={page} go={setPage} />}
        {kind === "invitations" && <InvitationRequests total={counts.invitations} page={page} go={setPage} />}
        {kind === "machines" && <MachineRequests rows={machines} page={page} go={setPage} />}
        {kind === "config_sync" && <ConfigSyncRequests rows={configSync} page={page} go={setPage} />}
        {kind === "passkey" && <PasskeyOffer add={addPasskey} />}
        {kind === "announcements" && <Notices notices={notices} unread={counts.announcements} />}
      </div>
    </div>
  )
}

const rowClass = "flex flex-col gap-2 border-b border-divider py-3 last:border-b-0"

function Answer({
  pending,
  error,
  answer,
  accept = "Accept",
}: {
  pending: boolean
  error?: Error | null
  answer: (reply: "accept" | "decline") => void
  accept?: string
}) {
  return (
    <>
      {error && (
        <span className="text-xs text-destructive">
          <ErrorMessage error={error} />
        </span>
      )}
      <div className="flex gap-2">
        <Button variant="outline" disabled={pending} onClick={() => answer("decline")}>
          Decline
        </Button>
        <Button disabled={pending} onClick={() => answer("accept")}>
          {accept}
        </Button>
      </div>
    </>
  )
}

function FileRequests({ total, page, go }: { total: number; page: number; go: (page: number) => void }) {
  const requests = useApiQuery({ ...waitingFilesQuery(page), placeholderData: (previous) => previous })
  return (
    <>
      {requests.data?.rows.map((request) => (
        <FileRequest key={request.request_id} request={request} />
      ))}
      <ListPager page={page} size={requestsPageSize} total={total} go={go} />
    </>
  )
}

function FileRequest({ request }: { request: InboxRequest }) {
  const queryClient = useQueryClient()
  const decide = useMutation({
    mutationFn: (reply: "accept" | "decline") => decideRequest(request, reply === "accept" ? "approve" : "decline"),
    onSuccess: async (_, reply) => {
      await queryClient.invalidateQueries({ queryKey: ["team-inbox"] })
      toast.success(reply === "accept" ? "Accepted" : "Declined")
    },
  })
  const size = formatBytes(request.total_bytes)
  return (
    <div className={rowClass}>
      <div className="flex min-w-0 flex-col gap-0.5">
        <RequestFileName request={request} />
        <span className="text-xs text-muted-foreground">
          {size} from {request.sender_name || "a teammate"} on {request.source_machine_name || "a removed machine"} to{" "}
          {request.destination_machine_name || "your machine"} · expires <Time iso={request.expires_at} relative />
        </span>
      </div>
      <Answer pending={decide.isPending} error={decide.error} answer={decide.mutate} />
    </div>
  )
}

function InvitationRequests({ total, page, go }: { total: number; page: number; go: (page: number) => void }) {
  const invitations = useApiQuery({ ...waitingInvitationsQuery(page), placeholderData: (previous) => previous })
  return (
    <>
      {invitations.data?.rows.map((invitation) => (
        <InvitationRequest key={invitation.invitation_id} invitation={invitation} />
      ))}
      <ListPager page={page} size={requestsPageSize} total={total} go={go} />
    </>
  )
}

function InvitationRequest({ invitation }: { invitation: TeamInvitation }) {
  const queryClient = useQueryClient()
  const track = useTrack()
  const answer = useMutation({
    mutationFn: (reply: "accept" | "decline") => answerInvitation(invitation.invitation_id, reply),
    onSuccess: async (_, reply) => {
      if (reply === "accept") track("invitation_accepted", { role: invitation.role })
      await queryClient.invalidateQueries({ queryKey: ["my-invitations"] })
      if (reply === "accept") await queryClient.invalidateQueries({ queryKey: workspacesQuery.queryKey })
      toast.success(reply === "accept" ? `Joined ${invitation.team_id}` : "Declined")
    },
  })
  return (
    <div className={rowClass}>
      <div className="flex min-w-0 flex-col gap-0.5">
        <span className="truncate">
          Join <span className="font-medium">{invitation.team_id}</span> as{" "}
          {roleLabels[invitation.role]?.toLowerCase() ?? invitation.role}
        </span>
        <span className="text-xs text-muted-foreground">
          {invitation.from_directory
            ? "Your company added you"
            : `Invited by ${invitation.created_by_name || invitation.created_by_email}`}{" "}
          · expires <Time iso={invitation.expires_at} relative />
        </span>
      </div>
      <Answer pending={answer.isPending} error={answer.error} answer={answer.mutate} accept="Join team" />
    </div>
  )
}

function MachineRequests({ rows, page, go }: { rows: MachineRequest[]; page: number; go: (page: number) => void }) {
  const from = (page - 1) * requestsPageSize
  return (
    <>
      {rows.slice(from, from + requestsPageSize).map((row) => (
        <MachineRequestRow key={`${row.team.team_id}/${row.request.machine_id}`} row={row} />
      ))}
      <ListPager page={page} size={requestsPageSize} total={rows.length} go={go} />
    </>
  )
}

function MachineRequestRow({ row }: { row: MachineRequest }) {
  const queryClient = useQueryClient()
  const answer = useMutation({
    mutationFn: (reply: "accept" | "decline") =>
      changeTeamMachine(row.team, row.request.machine_id, reply === "accept" ? "approve" : "decline"),
    onSuccess: async () => {
      await queryClient.invalidateQueries({ queryKey: ["team-summary"] })
      await queryClient.invalidateQueries({ queryKey: ["team", row.team.team_id] })
      await queryClient.invalidateQueries({ queryKey: ["machines"] })
    },
  })
  return (
    <div className={rowClass}>
      <span className="truncate">
        <span className="font-medium">{row.request.alias}</span> wants to join{" "}
        <span className="font-medium">{row.team.display_name || row.team.team_id}</span>
      </span>
      <Answer pending={answer.isPending} error={answer.error} answer={answer.mutate} />
    </div>
  )
}

function PasskeyOffer({ add }: { add: () => void }) {
  const skip = usePasskeyChange(answerPasskeyOffer)
  return (
    <div className={rowClass}>
      <span>Unlock your vault with a passkey</span>
      {skip.error && (
        <span className="text-xs text-destructive">
          <ErrorMessage error={skip.error} />
        </span>
      )}
      <div className="flex gap-2">
        <Button variant="outline" disabled={skip.isPending} onClick={() => skip.mutate()}>
          Not now
        </Button>
        <Button disabled={skip.isPending} onClick={add}>
          Add passkey
        </Button>
      </div>
    </div>
  )
}

function ConfigSyncRequests({
  rows,
  page,
  go,
}: {
  rows: ConfigTeamSyncRequest[]
  page: number
  go: (page: number) => void
}) {
  const from = (page - 1) * requestsPageSize
  return (
    <>
      {rows.slice(from, from + requestsPageSize).map((row) => (
        <ConfigSyncRequestRow key={`${row.machine_id}:${row.team_id}`} row={row} />
      ))}
      <ListPager page={page} size={requestsPageSize} total={rows.length} go={go} />
    </>
  )
}

function ConfigSyncRequestRow({ row }: { row: ConfigTeamSyncRequest }) {
  const queryClient = useQueryClient()
  // Also refreshes waitingConfigSyncQuery (keyed under ["config-sync", "team-requests"]).
  const refresh = () => queryClient.invalidateQueries({ queryKey: ["config-sync"] })
  const answer = useMutation({
    mutationFn: (reply: "accept" | "decline") => answerTeamSyncRequest(row, reply === "accept"),
    onSuccess: refresh,
    onError: (error) => {
      if (error instanceof ApiError && error.status === 409) void refresh()
    },
  })
  const [replacing, setReplacing] = useState(false)
  const team = row.team_name || row.team_id
  const machine = row.machine_name || row.machine_id
  const detail = teamRequestDetail(row)
  return (
    <div className={rowClass}>
      <div className="flex min-w-0 flex-col gap-0.5">
        <span className="truncate" title={`${team} wants to sync its config to ${machine}`}>
          <span className="font-medium">{team}</span> wants to sync its config to{" "}
          <span className="font-medium">{machine}</span>
        </span>
        <span className="truncate text-xs text-muted-foreground" title={detail}>
          {detail}
        </span>
      </div>
      <Answer
        pending={answer.isPending}
        error={answer.error}
        answer={(reply) => (reply === "accept" && replacesSync(row) ? setReplacing(true) : answer.mutate(reply))}
      />
      {replacing && replacesSync(row) && <AcceptTeamSync request={row} onClose={() => setReplacing(false)} />}
    </div>
  )
}

function Notices({ notices, unread }: { notices: AnnouncementNotice[]; unread: number }) {
  const queryClient = useQueryClient()
  const read = useMutation({
    mutationFn: markNoticesRead,
    // Read at once; the server's answer is the same set.
    onMutate: (ids: string[]) => {
      queryClient.setQueryData(announcementsQuery.queryKey, (old) =>
        old
          ? {
              ...old,
              notices: old.notices.map((n) => (ids.includes(n.id) ? { ...n, read: true } : n)),
              unread: old.notices.filter((n) => !n.read && !ids.includes(n.id)).length,
            }
          : old,
      )
    },
    onError: () => queryClient.invalidateQueries({ queryKey: announcementsQuery.queryKey }),
  })
  const unreadIds = notices.filter((n) => !n.read).map((n) => n.id)
  return (
    <div data-announcements>
      {unread > 0 && (
        <Button
          variant="secondary"
          className="self-start"
          disabled={read.isPending}
          onClick={() => read.mutate(unreadIds)}
        >
          Mark all as read
        </Button>
      )}
      {notices.map((notice) => (
        <div key={notice.id} className={rowClass} data-notice-read={notice.read}>
          <div className="flex min-w-0 items-baseline gap-2">
            {!notice.read && (
              <span className="size-2 shrink-0 self-center rounded-full bg-primary">
                <span className="sr-only">Unread</span>
              </span>
            )}
            <span className={notice.read ? "min-w-0 break-words" : "min-w-0 font-medium break-words"} data-sentence>
              {notice.title}
            </span>
          </div>
          {notice.body && (
            <p className="break-words text-muted-foreground" data-sentence>
              {notice.body}
            </p>
          )}
          <div className="flex items-center gap-3 text-xs text-muted-foreground">
            <Time iso={notice.sent_at} relative />
            {notice.link_url && (
              <span onClickCapture={() => !notice.read && read.mutate([notice.id])}>
                <AnnouncementLink url={notice.link_url}>Learn more</AnnouncementLink>
              </span>
            )}
            {!notice.read && (
              <Button
                variant="secondary"
                className="ml-auto"
                disabled={read.isPending}
                onClick={() => read.mutate([notice.id])}
              >
                Mark as read
              </Button>
            )}
          </div>
        </div>
      ))}
    </div>
  )
}
