"use client"

import { LockSimpleIcon, PencilSimpleIcon, PlayIcon, RecordIcon, ShareNetworkIcon, TerminalIcon, TerminalWindowIcon, UsersThreeIcon } from "@phosphor-icons/react"
import Link from "next/link"
import { useState } from "react"
import { ApiError, meQuery, useApiQuery, useWorkspace, type Machine } from "@/lib/api"
import { formatBytes } from "@/lib/format"
import {
  formatDuration,
  personalWorkspace,
  recordingKinds,
  recordingPageSize,
  recordingsQuery,
  recordingLoadError,
  type Recording,
  type RecordingKeys,
} from "@/lib/recordings"
import { allowRuleHref } from "@/lib/policy-rule"
import { memberNames, teamQuery } from "@/lib/teams"
import { usePageParam } from "@/lib/use-page-param"
import { useTimeFormat } from "@/lib/use-time-format"
import { cn } from "@/lib/utils"
import { CommandBlock } from "@/components/command-block"
import { ListPager } from "@/components/list-pager"
import { useListScope } from "@/components/list-scope"
import { ListToolbar, useUrlFilter } from "@/components/list-toolbar"
import { LoadError } from "@/components/load-error"
import { useCurrentMachine } from "@/components/machine-shell"
import { EnvUnlock } from "@/components/environment/env-unlock"
import { useRecordingKeyActions } from "@/components/recordings/recording-access"
import { RenameRecordingDialog, useRecordingNames, useRecordingTitle, useVaultUnlocked } from "@/components/recordings/recording-names"
import { ShareRecordingDialog } from "@/components/recordings/share-recording"
import { RowMenus, type Entry } from "@/components/row-menus"
import { TableRowsSkeleton } from "@/components/skeletons"
import { Time } from "@/components/time"
import { Button } from "@/components/ui/button"
import { Empty, EmptyContent, EmptyDescription, EmptyHeader, EmptyMedia, EmptyTitle } from "@/components/ui/empty"
import { ListHead, ListTable } from "@/components/list-table"

/** The machine page's Recordings tab. */
export function MachineRecordings() {
  return <RecordingList machine={useCurrentMachine()} />
}

/** The workspace's recordings (a team's, or your own), newest first, or one machine's (its tab, or the machine picked in the header). */
export function RecordingList({ machine: tabMachine }: { machine?: Machine }) {
  const workspace = useWorkspace()
  const { scope, machine } = useListScope(tabMachine)
  // Your personal machine shared into a team records under that team (recording_team_id), so its recordings are the
  // team's: on its tab and when it is picked in the header.
  const recordingTeam = machine?.recording_team_id
  const personal = !recordingTeam && workspace?.kind === "personal"
  const teamId = recordingTeam || (personal ? personalWorkspace : workspace?.kind === "team" ? workspace.id : "")
  const [kindName, setKind] = useUrlFilter("kind", "all")
  // The URL can say anything: an unknown kind reads as all.
  const kind = Object.hasOwn(recordingKinds, kindName) ? (kindName as Recording["kind"]) : undefined
  const pages = usePageParam(`${teamId}|${scope ?? ""}|${kind ?? ""}`)
  const query = useApiQuery(recordingsQuery(teamId, scope ?? undefined, pages.page, kind))
  const team = useApiQuery({ ...teamQuery(teamId), enabled: Boolean(teamId) && !personal })
  const members = team.data ? memberNames(team.data) : new Map<string, string>()

  const unlocked = useVaultUnlocked()
  const [asked, setAsked] = useState(false)
  const key = useRecordingKeyActions(teamId)

  if (query.error instanceof ApiError && query.error.code === "team_plan_required") return <TeamsOnly />
  const rows = query.data?.recordings ?? []
  // One unlock names every row; without a copy of the key it would open nothing.
  const locked = !unlocked && Boolean(query.data?.viewer_key) && rows.some((row) => row.name_sealed || row.command_sealed)
  if (query.isSuccess && query.data.total === 0 && !kind)
    return (
      <div className="flex flex-col gap-4">
        {key.notices}
        <Empty className="py-16" data-recordings-empty>
          <EmptyHeader>
            <EmptyMedia variant="icon">
              <RecordIcon />
            </EmptyMedia>
            <EmptyTitle>No recordings yet</EmptyTitle>
            <EmptyDescription>
              {personal ? (
                "Press Start recording in a terminal, or record one command, to replay it here."
              ) : (
                <>
                  Add a <code className="font-mono text-code">record</code> rule in the policy file, or press Start
                  recording in a terminal.
                </>
              )}
            </EmptyDescription>
          </EmptyHeader>
          {/* Settings belong to the selected team; a shared machine's team may not be the one selected. */}
          {!personal && !recordingTeam && ["owner", "admin", "auditor"].includes(workspace?.role ?? "") && (
            <EmptyContent>
              <Button
                variant="outline"
                size="lg"
                nativeButton={false}
                // An auditor reads the policy file; only owners and admins get a rule written into it.
                render={<Link href={workspace?.role === "auditor" ? "/access" : allowRuleHref(teamId, "record", machine ? `machine:${machine.alias}` : "machine:*")} />}
              >
                {workspace?.role === "auditor" ? "Open policy file" : "Add a recording rule"}
              </Button>
            </EmptyContent>
          )}
          {personal && (
            <EmptyContent className="w-full max-w-sm">
              <Button
                variant="outline"
                size="lg"
                nativeButton={false}
                render={<Link href={machine ? `/machines/${encodeURIComponent(machine.id)}/terminals` : "/terminals"} />}
              >
                Open Terminals
              </Button>
              <CommandBlock command={`pb exec ${machine?.alias ?? "<machine>"} --record -- <command>`} />
            </EmptyContent>
          )}
        </Empty>
      </div>
    )

  return (
    <section className="flex flex-col gap-3">
      {key.notices}
      <ListToolbar
        filters={[
          {
            key: "kind",
            label: "Kind",
            value: kind,
            options: { terminal: "Terminals", exec: "Commands" },
            onChange: (next) => setKind(next ?? "all"),
          },
        ]}
      >
        {locked && !asked && (
          <Button variant="outline" size="lg" onClick={() => setAsked(true)} data-recordings-show-names>
            <LockSimpleIcon />
            Show names
          </Button>
        )}
        {key.menu}
      </ListToolbar>
      {locked && asked && <EnvUnlock title="Names are encrypted. Enter your environment password to see them." />}
      {!(query.isError && !query.data) && (
        <ListTable data-recordings>
          <colgroup>
            <col />
            {!scope && <col className="hidden w-[20%] md:table-column xl:w-[15%]" />}
            <col className="hidden w-[18%] xl:table-column" />
            <col className="hidden w-36 sm:table-column" />
            <col className="hidden w-24 md:table-column" />
            <col className="hidden w-24 xl:table-column" />
            <col className="w-12" />
          </colgroup>
          <ListHead>
              <th>Recording</th>
              {!scope && <th className="hidden md:table-cell">Machine</th>}
              {!personal && <th className="hidden xl:table-cell">Person</th>}
              <th className="hidden sm:table-cell">Started</th>
              <th className="hidden md:table-cell">Duration</th>
              <th className="hidden text-right xl:table-cell">Size</th>
              <th className="w-12" aria-label="Actions" />
            </ListHead>
          {query.isPending ? (
            <tbody>
              <TableRowsSkeleton
                rows={8}
                columns={[
                  { bar: "w-40", second: "w-24" },
                  !scope && { className: "hidden md:table-cell", bar: "w-24" },
                  !personal && { className: "hidden xl:table-cell", bar: "w-32" },
                  { className: "hidden sm:table-cell", bar: "w-28" },
                  { className: "hidden md:table-cell", bar: "w-14" },
                  { className: "hidden xl:table-cell", bar: "w-12" },
                  { empty: true },
                ]}
              />
            </tbody>
          ) : (
            <tbody className="divide-y divide-divider border-b border-divider">
              {rows.map((recording) => (
                <Row key={recording.id} recording={recording} keys={query.data} showMachine={!scope} members={personal ? undefined : members} />
              ))}
            </tbody>
          )}
        </ListTable>
      )}
      {query.isSuccess && query.data.total === 0 && (
        <p className="py-6 text-center text-sm text-muted-foreground" data-recordings-none>
          No {kind && recordingKinds[kind].toLowerCase()} recordings here.
        </p>
      )}
      <ListPager page={pages.page} size={recordingPageSize} total={query.data?.total ?? 0} go={pages.go} />
      {query.isError && (
        <LoadError
          what="recordings"
          error={recordingLoadError(query.error)}
          retry={() => query.refetch()}
        />
      )}
    </section>
  )
}

/** members is undefined in the personal workspace, where every recording is yours and nobody is named. */
function Row({
  recording,
  keys,
  showMachine,
  members,
}: {
  recording: Recording
  keys?: RecordingKeys
  showMachine: boolean
  members?: Map<string, string>
}) {
  const { relative, now } = useTimeFormat(60_000)
  const me = useApiQuery(meQuery).data
  const live = recording.state === "recording"
  const deleted = recording.state === "deleted"
  const ended = recording.ended_at ? Date.parse(recording.ended_at) : now
  // The person recorded: the one who started it by hand, else everyone attached while it ran.
  const people = recording.started_by ? [recording.started_by] : recording.accounts
  const who = people.map((account) => (account === me?.id ? "You" : (members?.get(account) ?? account)))
  const href = `/recordings/${encodeURIComponent(recording.id)}`
  const person = members && (who.join(", ") || "Unknown")
  const exec = recording.kind === "exec"
  const KindIcon = exec ? TerminalIcon : TerminalWindowIcon
  const names = useRecordingNames(recording, keys)
  const { title, ran, code } = useRecordingTitle(recording.kind, recording.started_at, names)
  const [renaming, setRenaming] = useState(false)
  const [sharing, setSharing] = useState(false)
  const detail = [recording.run_as && `as ${recording.run_as}`, recording.exit_code != null && `exit ${recording.exit_code}`].filter(Boolean)
  const entries: Entry[] = [
    { kind: "item", label: "Play", icon: PlayIcon, href },
    { kind: "item", label: "Share…", icon: ShareNetworkIcon, disabled: !recording.shareable, onSelect: () => setSharing(true) },
    { kind: "item", label: "Rename…", icon: PencilSimpleIcon, disabled: !keys?.viewer_key, onSelect: () => setRenaming(true) },
  ]
  const row = (actions: React.ReactNode) => (
    <tr
      className={cn("relative data-popup-open:bg-surface [&>td]:h-14 [&>td]:px-3", !deleted && "transition-colors hover:bg-surface")}
      data-recording-id={recording.id}
    >
      <td data-recording-kind={recording.kind}>
        <div className="flex min-w-0 items-center gap-3">
          <KindIcon className="size-4 shrink-0 text-muted-foreground" />
          <div className="flex min-w-0 flex-col">
            <span
              className={cn("truncate font-medium", code && "font-mono text-code", deleted && "text-muted-foreground")}
              title={title}
              data-recording-title={names ? "open" : "sealed"}
            >
              {deleted ? (
                title
              ) : (
                <Link href={href} className="after:absolute after:inset-0">
                  {title}
                </Link>
              )}
            </span>
            <span className="truncate text-xs text-muted-foreground">
              {/* What the hidden columns would say, on a phone. */}
              {showMachine && <span className="md:hidden">{recording.machine_name} · </span>}
              {person && <span className="xl:hidden">{person}</span>}
              <span className="sm:hidden">
                {person && " · "}
                {relative(recording.started_at)}
              </span>
              {detail.length > 0 && (
                <>
                  <span className={person ? "xl:hidden" : "sm:hidden"}> · </span>
                  {detail.join(" · ")}
                </>
              )}
              {ran && (
                <>
                  <span className={detail.length > 0 ? undefined : person ? "xl:hidden" : "sm:hidden"}> · </span>
                  <span className="font-mono" title={ran} data-recording-ran>
                    {ran}
                  </span>
                </>
              )}
            </span>
          </div>
          {live && (
            <span className="ml-auto flex shrink-0 items-center gap-1.5 text-xs text-muted-foreground">
              <span className="size-1.5 rounded-full bg-destructive" aria-hidden />
              Recording
            </span>
          )}
          {recording.share && (
            <span
              className="ml-auto flex shrink-0 items-center gap-1.5 text-xs text-muted-foreground"
              title={`${recording.share.audience === "public" ? "Anyone with the link" : "People you chose"}${recording.share.expires_at ? `, ends ${relative(recording.share.expires_at)}` : ""}`}
              data-recording-shared={recording.share.audience}
            >
              <ShareNetworkIcon className="size-3.5" />
              Shared
            </span>
          )}
          {deleted && <span className="ml-auto shrink-0 text-xs text-muted-foreground">Deleted</span>}
        </div>
      </td>
      {showMachine && <td className="hidden truncate md:table-cell">{recording.machine_name}</td>}
      {person && <td className="hidden truncate text-muted-foreground xl:table-cell">{person}</td>}
      <td className="hidden text-muted-foreground sm:table-cell">
        <Time iso={recording.started_at} relative />
      </td>
      <td className="hidden text-muted-foreground md:table-cell">
        {ended ? formatDuration((ended - Date.parse(recording.started_at)) / 1000) : null}
      </td>
      <td className="hidden text-right text-muted-foreground tabular-nums xl:table-cell">
        {formatBytes(recording.bytes)}
      </td>
      <td className="text-right">{actions}</td>
    </tr>
  )
  if (deleted) return row(null)
  return (
    <RowMenus
      label={`Actions for ${title}`}
      entries={entries}
      row={row}
      dialogs={
        sharing ? (
          <ShareRecordingDialog id={recording.id} title={title} onClose={() => setSharing(false)} />
        ) : (
          renaming &&
          keys && <RenameRecordingDialog recording={recording} keys={keys} names={names} onClose={() => setRenaming(false)} />
        )
      }
    />
  )
}

/** A team without the Teams plan: its recordings need it (the personal workspace's never do). */
function TeamsOnly() {
  return (
    <Empty className="py-16" data-recordings-upgrade>
      <EmptyHeader>
        <EmptyMedia variant="icon">
          <UsersThreeIcon />
        </EmptyMedia>
        <EmptyTitle>Team recordings are part of Teams</EmptyTitle>
        <EmptyDescription>Upgrade this team to record its terminal sessions and replay them here.</EmptyDescription>
      </EmptyHeader>
      <EmptyContent>
        <Button size="lg" nativeButton={false} render={<Link href="/billing" />}>
          Upgrade
        </Button>
      </EmptyContent>
    </Empty>
  )
}
