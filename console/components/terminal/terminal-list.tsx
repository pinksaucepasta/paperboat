"use client"

import { HoverTip } from "@/components/hover-tip"
import { ArrowSquareOutIcon, PowerIcon, TerminalIcon, TerminalWindowIcon } from "@phosphor-icons/react"
import { useQueryClient } from "@tanstack/react-query"
import { Fragment, useDeferredValue } from "react"
import { toast } from "sonner"
import { useApiQuery, useMachines, useWorkspace, type Machine } from "@/lib/api"
import { formatRelative } from "@/lib/format"
import {
  closeTerminal,
  terminalTotalQuery,
  terminalKeys,
  terminalPageSize,
  terminalsPageQuery,
} from "@/lib/terminal/queries"
import { statusWords, terminalLabel, useTerminalDetails, type TerminalDetails } from "@/lib/terminal/details"
import { usePageParam } from "@/lib/use-page-param"
import { ListPager } from "@/components/list-pager"
import { terminalCanAttach, type TerminalSession } from "@/lib/terminal/use-terminal-connection"
import { useCurrentMachine } from "@/components/machine-shell"
import { NewTerminalButton } from "@/components/terminal/new-terminal"
import { ProgramTip } from "@/components/terminal/program-status"
import { StatusDot, WithDot } from "@/components/status-dot"
import { useListScope } from "@/components/list-scope"
import { ConfirmAction, ListToolbar, UrlScope, useUrlFilter } from "@/components/list-toolbar"
import { PageTabs, tabPanelProps } from "@/components/page-tabs"
import { RecordingList } from "@/components/recordings/recording-list"
import { RowMenus, type Entry } from "@/components/row-menus"
import { Badge } from "@/components/ui/badge"
import { Empty, EmptyContent, EmptyDescription, EmptyHeader, EmptyMedia, EmptyTitle } from "@/components/ui/empty"
import { LoadError } from "@/components/load-error"
import { ListOrEmpty } from "@/components/list-or-empty"
import { TextSkeleton } from "@/components/skeletons"
import { Skeleton } from "@/components/ui/skeleton"
import { Head, Rows, type Column } from "@/components/data-table"
import { ListTable } from "@/components/list-table"
import { Time } from "@/components/time"
import { copyWithToast } from "@/lib/clipboard"
import { useTimeFormat } from "@/lib/use-time-format"
import { useCount, useLastCount } from "@/lib/last-count"
import { cn } from "@/lib/utils"
import { useShellState } from "@/lib/use-shell-state"
import { useViewTotals } from "@/lib/use-view-totals"

const day = 86_400_000

/**
 * When a terminal was last in use: open ones are current (the server knows no activity time for them); closed ones ended at `closed_at`, or, without
 * one, were last active at `last_active_at`.
 */
function lastUsed(session: TerminalSession, now: number): number {
  if (terminalCanAttach(session)) return now
  const ended = session.closed_at ?? session.last_active_at
  return ended ? Date.parse(ended) : 0
}

/** "3 hours ago" within a day, then the day. */
function lastUsedLabel(time: number, now: number, date: ReturnType<typeof useTimeFormat>["date"]): string {
  const iso = new Date(time).toISOString()
  return now - time < day ? formatRelative(iso, now) : date(iso, "day")
}

/** Groups: Today, Yesterday, earlier this week, earlier this month, then months. */
function groupOf(
  time: number,
  now: number,
  date: (iso: string, style: "month") => string,
): { key: string; label: string } {
  if (!time) return { key: "older", label: "Earlier" }
  const today = new Date(now)
  today.setHours(0, 0, 0, 0)
  const start = today.getTime()
  const when = new Date(time)
  if (time >= start) return { key: "today", label: "Today" }
  if (time >= start - day) return { key: "yesterday", label: "Yesterday" }
  if (time >= start - 6 * day) return { key: "week", label: "Earlier this week" }
  if (when.getMonth() === today.getMonth() && when.getFullYear() === today.getFullYear())
    return { key: "month", label: "Earlier this month" }
  return { key: `${when.getFullYear()}-${when.getMonth()}`, label: date(when.toISOString(), "month") }
}

type View = "open" | "closed" | "recordings"

/** The machine page's Terminals tab. */
export function MachineTerminals() {
  const machine = useCurrentMachine()
  return (
    <UrlScope>
      <TerminalList machine={machine} />
    </UrlScope>
  )
}

/**
 * The workspace's terminals, or only those on one machine (its Terminals
 * tab, or the machine picked in the header), where the Machine column would only repeat it.
 */
export function TerminalList({ machine: tabMachine }: { machine?: Machine }) {
  const { scope, machine } = useListScope(tabMachine)
  const workspace = useWorkspace()
  const ws = workspace?.id ?? ""
  const { now, date } = useTimeFormat(60_000)
  const machines = useMachines(30_000)
  // In the address, so that the browser's Back returns to the view that was left.
  const [asked, setView] = useUrlFilter("view", "open")
  const view: View = asked === "closed" || asked === "recordings" ? asked : "open"
  const [search, setSearch] = useShellState("terminal/terminal-list.tsx:search", "")
  const q = useDeferredValue(search.trim())
  const pages = usePageParam(`${view}|${q}|${scope ?? ""}`)
  const query = useApiQuery({
    ...terminalsPageQuery({
      workspace: ws,
      closed: view === "closed",
      q,
      page: pages.page,
      machine: scope ?? undefined,
    }),
    enabled: Boolean(workspace) && view !== "recordings",
  })
  const total = query.data?.total ?? 0
  const [openTotal, closedTotal] = useViewTotals(
    [terminalTotalQuery(ws, false, scope ?? undefined), terminalTotalQuery(ws, true, scope ?? undefined)],
    view === "closed" ? 1 : 0,
    view === "recordings" ? { isPlaceholderData: false } : query,
    { searching: q !== "" || view === "recordings", enabled: Boolean(workspace) },
  )
  // A total that failed to load shows no number, rather than one that never arrives.
  const counted = (count?: number) => count ?? (query.isError ? null : undefined)
  const everything = openTotal === undefined || closedTotal === undefined ? undefined : openTotal + closedTotal
  const shown = (query.data?.items ?? []).map((session) => ({ session, time: lastUsed(session, now) }))
  const told = useTerminalDetails(query.data?.items ?? [], ws)

  // Open terminals are current: live ones first (the server lists those somebody is in before the rest), then those
  // whose machine isn't reporting them (shown as last reported). Closed ones group by when they were used.
  const groups: { key: string; label?: string; rows: typeof shown }[] = []
  if (view === "open") {
    const live = shown.filter(({ session }) => session.state !== "unavailable")
    const away = shown.filter(({ session }) => session.state === "unavailable")
    if (live.length) groups.push({ key: "open", rows: live })
    if (away.length) groups.push({ key: "away", label: "Offline machines", rows: away })
  } else
    // The server lists closed terminals newest closed first, which is the order of the groups.
    for (const row of shown) {
      const { key, label } = groupOf(row.time, now, date)
      const group = groups.at(-1)
      if (group?.key === key) group.rows.push(row)
      else groups.push({ key, label, rows: [row] })
    }

  // By the address: known before the session and the machine are (the prerendered shell).
  const remembered = "terminals:{workspace}:{machine}"
  const offline = groups.find((group) => group.key === "away")?.rows.length ?? 0
  const lastRows = useLastCount(`${remembered}:${view}`, query.data ? shown.length - offline : undefined)
  const lastOffline = useLastCount(`${remembered}:offline`, query.data && view === "open" ? offline : undefined)
  // Running shows only when a visible terminal can say what it runs (an unreachable one can't), so the name gets the
  // room otherwise. The first page is read on the server (terminals/page.tsx); before any data (the static shell) the
  // last visit's answer decides.
  const running = view === "open" && shown.some(({ session }) => session.state === "running")
  const quietKey = "terminals-quiet:{workspace}:{machine}"
  useLastCount(quietKey, query.data && view === "open" ? Number(!running) : undefined)

  // What the rows say depends on the machines' own answers: the placeholders say as much as the rows did the last time.
  const asking = shown.some(({ session }) => isAsking(session, told[session.id]))
  const every30 = 2 ** 30 - 1
  const some = (has: (row: (typeof shown)[number]) => boolean) =>
    query.data && (shown.some(has) ? every30 : asking ? undefined : 0)
  // Which of the first rows have a second line, a bit each.
  const lastLines = useLastCount(`{path}:${view}-lines`, undefined) ?? every30
  const lines =
    query.data &&
    (groups[0]?.rows ?? []).slice(0, 30).reduce((sum, { session }, row) => {
      const details = told[session.id]
      const has = isAsking(session, details) ? lastLines & (1 << row) : secondLine(session, details)
      return sum + (has ? 1 << row : 0)
    }, 0)
  useLastCount(`{path}:${view}-lines`, lines)
  const hasLine = (row: number) => row >= 0 && row < 30 && ((lines ?? lastLines) & (1 << row)) !== 0
  const answered = useCount(
    `${view}-answered`,
    some(({ session }) => Boolean(told[session.id]?.folder)),
    every30,
  )
  const answer = (offline: boolean, className: string) =>
    !offline &&
    answered > 0 && (
      <div data-line={`{path}:${view}-answered`}>
        <TextSkeleton line="h-5" className={className} />
      </div>
    )
  // Closed ones: how many rows each group had, as the digits of one number (a page has at most 50; the first eight groups).
  const sizes = useLastCount(
    `${remembered}:groups`,
    query.data && view === "closed" && now > 0
      ? groups.slice(0, 8).reduce((sum, group) => sum * 51 + group.rows.length, 0)
      : undefined,
  )

  const views = [
    { id: "open" as const, title: "Open", count: counted(openTotal) },
    { id: "closed" as const, title: "Closed", count: counted(closedTotal) },
    { id: "recordings" as const, title: "Recordings" },
  ]
  const tabBar = <PageTabs label="Terminals" tabs={views} value={view} onChange={setView} />
  const empty = (
    <section className="flex flex-col gap-6">
      {/* A member with no terminals of their own still reaches the team's recordings. */}
      {tabBar}
      <Empty className="py-16">
        <EmptyHeader>
          <EmptyMedia variant="icon">
            <TerminalIcon />
          </EmptyMedia>
          <EmptyTitle>No terminals yet</EmptyTitle>
          <EmptyDescription>
            {machine ? `Open a shell on ${machine.alias}.` : "Open a shell on any of your machines."} The shell keeps
            running after you close the tab, and you can share it.
          </EmptyDescription>
        </EmptyHeader>
        <EmptyContent>
          <NewTerminalButton machine={machine} />
        </EmptyContent>
      </Empty>
    </section>
  )
  if (view === "recordings")
    return (
      <section className="flex flex-col gap-6">
        {tabBar}
        <div {...tabPanelProps(view)}>
          <RecordingList machine={tabMachine} openTerminals={() => setView("open")} />
        </div>
      </section>
    )

  type Listed = (typeof shown)[number]
  /** With or without the Running column; `offline`: placeholders of terminals whose machine is away. */
  const columnsOf = (running: boolean, offline = false): Column<Listed>[] => [
    {
      header: "Terminal",
      loading: (row) => (
        <>
          <TextSkeleton line="h-5" className="w-48" />
          {!offline && hasLine(row) && (
            <div data-line={`{path}:${view}-lines`}>
              <TextSkeleton line="text-xs" className="w-32" />
            </div>
          )}
        </>
      ),
      cell: (listed) => (
        <TerminalName
          session={listed.session}
          details={told[listed.session.id]}
          machines={machines}
          now={now}
          line={hasLine(groups[0].rows.indexOf(listed))}
        />
      ),
    },
    !scope && {
      header: "Machine",
      className: "hidden w-[16%] md:table-cell",
      cellClassName: "text-foreground",
      bar: "w-20",
      cell: ({ session }) => session.target.name,
    },
    running && {
      header: "Running",
      className: "hidden w-[18%] xl:table-cell",
      loading: () => answer(offline, "w-16"),
      // Unknown stays blank: what an unreachable terminal runs isn't known while its machine is away.
      cell: ({ session }) => {
        const details = told[session.id]
        if (isAway(session)) return ""
        if (isAsking(session, details)) return answered > 0 && <Skeleton className="h-2.5 w-16" />
        // What's running, when the name does not say it already: the program's own window title, or the program.
        const name = terminalLabel(session, details)
        return [details?.title, details?.foreground_process].find((said) => said && !name.startsWith(said))
      },
    },
    {
      header: "Folder",
      className: "hidden w-[20%] lg:table-cell",
      loading: () => answer(offline, "w-28"),
      cell: ({ session }) =>
        isAsking(session, told[session.id])
          ? answered > 0 && <Skeleton className="h-2.5 w-28" />
          : !isAway(session) && <span className="block truncate font-mono text-code">{told[session.id]?.folder}</span>,
    },
    {
      header: "Started",
      className: "hidden w-36 xl:table-cell",
      bar: "w-28",
      cell: ({ session }) => session.created_at && <Time iso={session.created_at} relative />,
    },
    view === "closed" && {
      header: "State",
      className: "hidden w-36 sm:table-cell",
      bar: "w-20",
      cell: ({ session }) => <ClosedState session={session} />,
    },
    view === "closed" && {
      header: "Ended",
      className: "hidden w-32 sm:table-cell",
      bar: "w-20",
      cell: ({ time }) => (time && now > 0 ? lastUsedLabel(time, now, date) : ""),
    },
  ]
  const rowsOf = {
    lastLine: true,
    rowKey: ({ session }: Listed) => session.id,
    rowProps: ({ session }: Listed) => ({ still: !terminalCanAttach(session) || isAway(session) }),
    menu: ({ session }: Listed, draw: (menu?: React.ReactNode) => React.ReactElement) => (
      <TerminalMenu session={session} details={told[session.id]} row={draw} />
    ),
  }
  const lastGroups: number[] = []
  for (let rest = sizes ?? 0; rest > 0; rest = Math.floor(rest / 51)) lastGroups.unshift(rest % 51)
  const loading = (quiet: boolean) => {
    const running = view === "open" && !quiet
    const rows = (count: number, list: string, offline = false) => (
      <Rows
        {...rowsOf}
        items={undefined}
        columns={columnsOf(running, offline)}
        placeholders={count}
        countKey={`terminals:{workspace}:{machine}:${list}`}
      />
    )
    return (
      <ListTable>
        <Head columns={columnsOf(running)} menu />
        {view === "closed" &&
          lastGroups.map((size, group) => (
            <Fragment key={group}>
              <tbody>
                <tr>
                  <SpanShown scope={Boolean(scope)} running={false} ended>
                    <GroupLabel />
                  </SpanShown>
                </tr>
              </tbody>
              {rows(size, view)}
            </Fragment>
          ))}
        {!(view === "closed" && lastGroups.length > 0) &&
          rows(lastRows ?? Math.min((view === "open" ? openTotal : closedTotal) ?? 5, terminalPageSize), view)}
        {view === "open" && (
          <>
            {/* Shown only over rows. */}
            <tbody className="[&:not(:has(+tbody>tr))]:hidden">
              <tr>
                <SpanShown scope={Boolean(scope)} running={running} ended={false}>
                  <GroupLabel label="Offline machines" />
                </SpanShown>
              </tr>
            </tbody>
            {/* With no live row to copy, one of its own. */}
            {rows(lastOffline ?? Number(quiet), "offline", true)}
          </>
        )}
      </ListTable>
    )
  }

  const list = (
    <section className="flex flex-col gap-6">
      {tabBar}
      <div {...tabPanelProps(view)} className="flex flex-col gap-3">
        <ListToolbar search={{ value: search, onChange: setSearch, placeholder: "Search terminals" }}>
          {/* A machine's page has it in its header. */}
          {!tabMachine && <NewTerminalButton machine={machine} />}
        </ListToolbar>
        <div>
          {query.isPending &&
            (view === "open" ? (
              <ListOrEmpty name={quietKey} isEmpty={undefined} empty={loading(true)}>
                {loading(false)}
              </ListOrEmpty>
            ) : (
              loading(false)
            ))}
          {query.data && (
            <ListTable>
              <Head columns={columnsOf(running)} menu />
              {groups.map((group) => (
                <Fragment key={group.key}>
                  {group.label && (
                    <tbody>
                      <tr>
                        <SpanShown scope={Boolean(scope)} running={running} ended={view === "closed"}>
                          <GroupLabel label={group.label} count={group.rows.length} />
                        </SpanShown>
                      </tr>
                    </tbody>
                  )}
                  <Rows {...rowsOf} items={group.rows} columns={columnsOf(running)} />
                </Fragment>
              ))}
            </ListTable>
          )}
          <ListPager page={pages.page} size={terminalPageSize} total={total} go={pages.go} />
          {query.isError && <LoadError what="terminals" error={query.error} retry={() => query.refetch()} />}
          {query.isSuccess && shown.length === 0 && (
            <p className="py-12 text-center text-sm text-muted-foreground">
              {q ? `No terminals match “${q}”` : view === "open" ? "No open terminals" : "No closed terminals"}
            </p>
          )}
        </div>
      </div>
    </section>
  )
  return (
    <ListOrEmpty
      isEmpty={q || query.isError ? false : everything === undefined ? undefined : everything === 0}
      empty={empty}
    >
      {list}
    </ListOrEmpty>
  )
}

/** The command that continues this terminal in a terminal app on your computer. */
function localCommand(session: TerminalSession) {
  return session.role === "owner"
    ? `pb session attach ${session.target.name} ${session.id}`
    : `pb session join ${session.id}`
}

/** The workspace's machines, read once by the list: a read of its own per row would keep a copy of all of them per row. */
type Machines = ReturnType<typeof useMachines>

/**
 * The dot behind an open terminal's name. Green: a tab or a `pb` client is in it; grey: it runs with nobody in it, or its
 * machine is offline; amber: the machine is online but doesn’t answer for it. Until the machine says, the server's
 * in-use value stands. A program that says how its work goes has the dot instead.
 */
function TerminalDot({
  session,
  details,
  now,
  machines,
}: {
  session: TerminalSession
  details: TerminalDetails | null | undefined
  now: number
  machines: Machines
}) {
  const { date } = useTimeFormat()
  const dot = (label: string, color: { online: boolean; warn?: boolean }, more?: React.ReactNode) => (
    <HoverTip label={label} content={<StatusDot {...color} />}>
      {label}
      {more}
    </HoverTip>
  )
  if (details?.status && session.state === "running") return <ProgramTip status={details.status} />
  if (details?.participants ? details.participants.length : session.in_use) return dot("In use", { online: true })
  if (session.state === "unavailable") {
    if (session.target.status !== "offline") return dot("Machine not answering", { online: false, warn: true })
    const seen = machines.data?.find((machine) => machine.id === session.target.machine_id)?.last_seen_at
    const since = seen ? ` since ${date(seen, now && now - Date.parse(seen) < day ? "time" : "day")}` : ""
    return dot(
      `Machine offline${since}`,
      { online: false },
      <span className="max-w-64">
        The terminal comes back when the machine reconnects, and closes after 30 days offline.
      </span>,
    )
  }
  return dot(details?.participants ? "Idle" : "Running", { online: false })
}

/** A group's name above its rows, like a table section header; placeholders while loading. */
function GroupLabel({ label, count }: { label?: string; count?: number }) {
  return (
    <span className="flex h-[1lh] items-center gap-1.5 text-xs text-muted-foreground">
      {label ?? <Skeleton className="h-2.5 w-24" />}
      {count === undefined ? <Skeleton className="h-2.5 w-3" /> : <span className="tabular-nums">· {count}</span>}
    </span>
  )
}

/**
 * Why a closed terminal ended (`closed_reason`, absent on terminals closed before the server kept it): a word for the
 * list, and the whole of it on hover.
 */
function closedReason(session: TerminalSession): [word: string, whole: string] | undefined {
  switch (session.closed_reason) {
    case "user_closed":
      // Anyone who may manage it can close it; only the owner's own close is certainly "you".
      return session.role === "owner" ? ["Closed by you", "Closed by you"] : ["Closed", "Closed"]
    case "host_closed":
      return ["Ended", "Ended on the machine"]
    case "exited":
      return ["Exited", "Program exited"]
    case "host_gone":
      return ["Lost", "Gone from the machine"]
    case "unreachable_timeout":
      return ["Timed out", "Machine unreachable for 30 days"]
  }
}

function ClosedState({ session }: { session: TerminalSession }) {
  const reason = closedReason(session)
  if (!reason) return null
  const [word, whole] = reason
  return <span title={whole}>{word}</span>
}

/** Open, but its machine isn't reporting it: nothing to attach to until the machine is back. */
const isAway = (session: TerminalSession) => terminalCanAttach(session) && session.state === "unavailable"

/** What a terminal's machine says about it: undefined until it answered, null when it did not. */
type Details = TerminalDetails | null | undefined

const isAsking = (session: TerminalSession, details: Details) =>
  terminalCanAttach(session) && !isAway(session) && details === undefined

/** Under a terminal's name: what its program says, or the made-up name when the shell has a title. */
const secondLine = (session: TerminalSession, details: Details) =>
  (terminalCanAttach(session) && !isAway(session) && details?.status?.message) ||
  (terminalLabel(session, details) !== session.name ? session.name : undefined)

function TerminalName({
  session,
  details,
  machines,
  now,
  line,
}: {
  session: TerminalSession
  details: Details
  machines: Machines
  now: number
  /** It had a second line the last time: its place is kept until the machine has answered. */
  line: boolean
}) {
  const open = terminalCanAttach(session)
  const name = terminalLabel(session, details)
  const status = open && !isAway(session) ? details?.status : undefined
  const second = secondLine(session, details)
  const label = "truncate-x min-w-0 font-medium trim-cap"
  return (
    <div className="flex min-w-0 items-center gap-2">
      <span className="flex min-w-0 flex-col">
        <span className="flex min-w-0 items-baseline gap-1.5">
          <WithDot
            capitals
            dot={open && <TerminalDot session={session} details={details} now={now} machines={machines} />}
          >
            {open && !isAway(session) ? (
              // Terminals open in their own tab, like a meeting from a calendar.
              <a
                href={hrefOf(session)}
                target="_blank"
                rel="noopener"
                className={cn(label, "after:absolute after:inset-0")}
              >
                {name}
              </a>
            ) : (
              // A closed terminal's shell is gone, and an unreachable one can't be opened until its machine is back.
              <span className={cn(label, "text-muted-foreground")}>{name}</span>
            )}
          </WithDot>
          {status && (
            <span className="shrink-0 text-xs text-muted-foreground trim-cap" aria-hidden>
              {statusWords[status.state]}
            </span>
          )}
        </span>
        {/* What the program says, or the made-up name under the shell's title, small and muted, as the app's list shows it:
            inline it widened the name column until other columns had no room. */}
        {second ? (
          <span className="truncate text-xs text-muted-foreground">{second}</span>
        ) : (
          line && isAsking(session, details) && <TextSkeleton line="text-xs" className="w-32" />
        )}
      </span>
      {/* Someone else's terminal; your own need no label. */}
      {session.role !== "owner" && (
        <Badge variant="outline" className="font-normal text-muted-foreground trim-cap">
          {session.role === "viewer" ? "View only" : "Shared"}
        </Badge>
      )}
    </div>
  )
}

const hrefOf = (session: TerminalSession) => `/terminals/${encodeURIComponent(session.id)}`

function TerminalMenu({
  session,
  details,
  row,
}: {
  session: TerminalSession
  details: Details
  row: (menu?: React.ReactNode) => React.ReactElement
}) {
  const queryClient = useQueryClient()
  const [closing, setClosing] = useShellState(`terminal/terminal-list.tsx:closing:${session.id}`, false)
  const away = isAway(session)
  const offline = session.target.status === "offline"
  const name = terminalLabel(session, details)
  const close: Entry[] = session.can_manage
    ? [{ kind: "item", label: "Close terminal", icon: PowerIcon, destructive: true, onSelect: () => setClosing(true) }]
    : []
  const entries: Entry[] = away
    ? close
    : terminalCanAttach(session)
      ? [
          {
            kind: "item",
            label: "Open in new tab",
            icon: ArrowSquareOutIcon,
            onSelect: () => window.open(hrefOf(session), "_blank", "noopener"),
          },
          {
            kind: "item",
            label: "Continue in local terminal",
            icon: TerminalWindowIcon,
            onSelect: () => void copyWithToast(localCommand(session), "Command", "Run it in your terminal app."),
          },
          ...(close.length ? ([{ kind: "separator" }, ...close] satisfies Entry[]) : []),
        ]
      : []

  if (!entries.length) return row()
  return (
    <RowMenus
      label={`Actions for ${name}`}
      entries={entries}
      row={row}
      dialogs={
        <ConfirmAction
          open={closing}
          onOpenChange={setClosing}
          title={`Close ${name}?`}
          description={
            away && offline
              ? `${session.target.name} is offline. This terminal moves to Closed now; its shell ends when ${session.target.name} reconnects.`
              : `The shell on ${session.target.name} ends for everyone, along with anything running in it.`
          }
          action="Close terminal"
          pending="Closing…"
          mutation={{
            mutationFn: () => closeTerminal(session.target.machine_id, session.id),
            onSuccess: async () => {
              await queryClient.invalidateQueries({ queryKey: terminalKeys.list })
              toast.success(`${name} closed`, {
                description: away && offline ? `Its shell ends when ${session.target.name} reconnects.` : undefined,
              })
            },
          }}
        />
      }
    />
  )
}

/**
 * A group heading's cell, spanning just the columns shown at each width (Terminal and the "…" on a
 * phone, then Status, Machine, Folder, Running and Started as they appear). One cell spanning every column,
 * hidden ones included, gave the table phantom columns that squeezed the names to "smok…" on a phone.
 */
function SpanShown({
  scope,
  running,
  ended,
  children,
}: {
  scope: boolean
  running: boolean
  ended: boolean
  children: React.ReactNode
}) {
  const sm = ended ? 4 : 2
  const md = sm + (scope ? 0 : 1)
  const spans: [string, number][] = [
    ["sm:hidden", 2],
    ["hidden sm:table-cell md:hidden", sm],
    ["hidden md:table-cell lg:hidden", md],
    ["hidden lg:table-cell xl:hidden", md + 1],
    ["hidden xl:table-cell", md + 2 + (running ? 1 : 0)],
  ]
  return spans.map(([display, span]) => (
    <th key={display} colSpan={span} className={cn("px-3 pt-4 pb-2 text-left text-xs font-normal", display)}>
      {children}
    </th>
  ))
}
