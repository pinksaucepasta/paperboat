"use client"

import { StatusDot } from "@/components/status-dot"
import { HoverTip } from "@/components/hover-tip"
import {
  LockSimpleIcon,
  PencilSimpleIcon,
  PlayIcon,
  PlusIcon,
  RecordIcon,
  ShareNetworkIcon,
  TerminalIcon,
  TerminalWindowIcon,
  UsersThreeIcon,
} from "@phosphor-icons/react"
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
import { sharedWith } from "@/lib/recording-share"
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
import {
  RenameRecordingDialog,
  useRecordingNames,
  useRecordingTitle,
  useVaultUnlocked,
} from "@/components/recordings/recording-names"
import { ShareRecordingDialog } from "@/components/recordings/share-recording"
import { RowMenus, type Entry } from "@/components/row-menus"
import { Time } from "@/components/time"
import { Button } from "@/components/button"
import { Empty, EmptyContent, EmptyDescription, EmptyHeader, EmptyMedia, EmptyTitle } from "@/components/ui/empty"
import { Table } from "@/components/data-table"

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

  const me = useApiQuery(meQuery).data
  const { now } = useTimeFormat(60_000)

  const unlocked = useVaultUnlocked()
  const [asked, setAsked] = useState(false)
  const key = useRecordingKeyActions(teamId)

  if (query.error instanceof ApiError && query.error.code === "team_plan_required") return <TeamsOnly />
  const rows = query.data?.recordings ?? []
  // One unlock names every row; without a copy of the key it would open nothing.
  const locked =
    !unlocked && Boolean(query.data?.viewer_key) && rows.some((row) => row.name_sealed || row.command_sealed)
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
          <EmptyContent className="w-full max-w-sm">
            {/* Settings belong to the selected team; a shared machine's team may not be the one selected. */}
            {!personal && !recordingTeam && ["owner", "admin", "auditor"].includes(workspace?.role ?? "") && (
              <Button
                variant={workspace?.role === "auditor" ? "outline" : "default"}
                size="lg"
                nativeButton={false}
                // An auditor reads the policy file; only owners and admins get a rule written into it.
                render={
                  <Link
                    href={
                      workspace?.role === "auditor"
                        ? "/access"
                        : allowRuleHref(teamId, "record", machine ? `machine:${machine.alias}` : "machine:*")
                    }
                  />
                }
              >
                {workspace?.role === "auditor" ? (
                  "Open policy file"
                ) : (
                  <>
                    <PlusIcon data-icon="inline-start" />
                    Add a recording rule
                  </>
                )}
              </Button>
            )}
            <Button
              variant="outline"
              size="lg"
              nativeButton={false}
              render={<Link href={machine ? `/machines/${encodeURIComponent(machine.id)}/terminals` : "/terminals"} />}
            >
              Open terminals
            </Button>
            {personal && <CommandBlock command={`pb exec ${machine?.alias ?? "<machine>"} --record -- <command>`} />}
          </EmptyContent>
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
        <Table
          data-recordings
          lastLine
          items={query.data?.recordings}
          rowKey={(recording) => recording.id}
          rowProps={(recording) => ({ "data-recording-id": recording.id, still: recording.state === "deleted" })}
          menu={(recording, draw) =>
            recording.state === "deleted" ? (
              draw()
            ) : (
              <RecordingMenu recording={recording} keys={query.data} row={draw} />
            )
          }
          placeholders={8}
          columns={[
            {
              header: "Recording",
              bar: "w-40",
              cell: (recording) => <RecordingTitle recording={recording} keys={query.data} />,
            },
            !scope && {
              header: "Machine",
              className: "hidden w-[20%] md:table-cell xl:w-[15%]",
              cellClassName: "text-foreground",
              bar: "w-24",
              cell: (recording) => recording.machine_name,
            },
            // In the personal workspace every recording is yours and nobody is named.
            !personal && {
              header: "Person",
              className: "hidden w-[14%] xl:table-cell",
              bar: "w-32",
              cell: (recording) => {
                // The person recorded: the one who started it by hand, else everyone attached while it ran.
                const people = recording.started_by ? [recording.started_by] : recording.accounts
                const who = people.map((account) => (account === me?.id ? "You" : (members.get(account) ?? account)))
                return who.join(", ") || "Unknown"
              },
            },
            {
              header: "Result",
              className: "hidden w-32 xl:table-cell",
              bar: "w-20",
              cell: (recording) =>
                [
                  recording.run_as && `as ${recording.run_as}`,
                  recording.exit_code != null && `exit ${recording.exit_code}`,
                ]
                  .filter(Boolean)
                  .join(" · "),
            },
            {
              header: "Started",
              className: "hidden w-36 sm:table-cell",
              bar: "w-28",
              cell: (recording) => <Time iso={recording.started_at} relative />,
            },
            {
              header: "Duration",
              className: "hidden w-24 md:table-cell",
              bar: "w-14",
              cell: (recording) => {
                const ended = recording.ended_at ? Date.parse(recording.ended_at) : now
                return ended ? formatDuration((ended - Date.parse(recording.started_at)) / 1000) : null
              },
            },
            {
              header: "Size",
              className: "hidden w-24 text-right xl:table-cell",
              cellClassName: "tabular-nums",
              bar: "w-12",
              cell: (recording) => formatBytes(recording.bytes),
            },
          ]}
        />
      )}
      {query.isSuccess && query.data.total === 0 && (
        <p className="py-6 text-center text-sm text-muted-foreground" data-recordings-none>
          No {kind && recordingKinds[kind].toLowerCase()} recordings here.
        </p>
      )}
      <ListPager page={pages.page} size={recordingPageSize} total={query.data?.total ?? 0} go={pages.go} />
      {query.isError && (
        <LoadError what="recordings" error={recordingLoadError(query.error)} retry={() => query.refetch()} />
      )}
    </section>
  )
}

type NamedRecording = { recording: Recording; keys?: RecordingKeys }

/** What it is called, which opens it, whether it still runs and who else sees it. */
function RecordingTitle({ recording, keys }: NamedRecording) {
  const { relative } = useTimeFormat(60_000)
  const deleted = recording.state === "deleted"
  const KindIcon = recording.kind === "exec" ? TerminalIcon : TerminalWindowIcon
  const names = useRecordingNames(recording, keys)
  const { title, ran, code } = useRecordingTitle(recording.kind, recording.started_at, names)
  return (
    <div className="flex min-w-0 items-center gap-3" data-recording-kind={recording.kind}>
      <KindIcon className="size-4 shrink-0 text-muted-foreground" />
      <span
        className={cn(
          "min-w-0 truncate font-medium",
          code && "font-mono text-code",
          deleted && "text-muted-foreground",
        )}
        title={ran ?? title}
        data-recording-title={names ? "open" : "sealed"}
      >
        {deleted ? (
          title
        ) : (
          <Link href={`/recordings/${encodeURIComponent(recording.id)}`} className="after:absolute after:inset-0">
            {title}
          </Link>
        )}
      </span>
      {recording.state === "recording" && <HoverTip label="Recording" content={<StatusDot online={false} bad />} />}
      {recording.share && (
        <span className="flex shrink-0 text-muted-foreground" data-recording-shared={recording.share.audience}>
          <HoverTip
            label={`Shared: ${sharedWith[recording.share.audience]}${recording.share.expires_at ? `, ends ${relative(recording.share.expires_at)}` : ""}`}
            content={<ShareNetworkIcon className="size-3.5" />}
          />
        </span>
      )}
      {deleted && <span className="ml-auto shrink-0 text-xs text-muted-foreground">Deleted</span>}
    </div>
  )
}

function RecordingMenu({
  recording,
  keys,
  row,
}: NamedRecording & { row: (actions: React.ReactNode) => React.ReactElement }) {
  const names = useRecordingNames(recording, keys)
  const { title } = useRecordingTitle(recording.kind, recording.started_at, names)
  const [renaming, setRenaming] = useState(false)
  const [sharing, setSharing] = useState(false)
  const entries: Entry[] = [
    { kind: "item", label: "Play", icon: PlayIcon, href: `/recordings/${encodeURIComponent(recording.id)}` },
    {
      kind: "item",
      label: "Share",
      icon: ShareNetworkIcon,
      disabled: !recording.shareable,
      onSelect: () => setSharing(true),
    },
    {
      kind: "item",
      label: "Rename",
      icon: PencilSimpleIcon,
      disabled: !keys?.viewer_key,
      onSelect: () => setRenaming(true),
    },
  ]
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
          keys && (
            <RenameRecordingDialog recording={recording} keys={keys} names={names} onClose={() => setRenaming(false)} />
          )
        )
      }
    />
  )
}

/** A team without the Team plan: its recordings need it (the personal workspace's never do). */
function TeamsOnly() {
  return (
    <Empty className="py-16" data-recordings-upgrade>
      <EmptyHeader>
        <EmptyMedia variant="icon">
          <UsersThreeIcon />
        </EmptyMedia>
        <EmptyTitle>Team recordings are part of the Team plan</EmptyTitle>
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
