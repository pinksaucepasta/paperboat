"use client"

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
import { terminalLabel, useTerminalDetails, type TerminalDetails } from "@/lib/terminal/details"
import { usePageParam } from "@/lib/use-page-param"
import { useWorkspaceId } from "@/lib/workspace"
import { ListPager } from "@/components/list-pager"
import { terminalCanAttach, type TerminalSession } from "@/lib/terminal/use-terminal-connection"
import { useCurrentMachine } from "@/components/machine-shell"
import { NewTerminalButton } from "@/components/terminal/new-terminal"
import { StatusDot } from "@/components/status-dot"
import { useListScope } from "@/components/list-scope"
import { ConfirmAction, ListToolbar, useUrlValue } from "@/components/list-toolbar"
import { PageTabs, tabPanelProps } from "@/components/page-tabs"
import { RecordingList } from "@/components/recordings/recording-list"
import { RowMenus, type Entry } from "@/components/row-menus"
import { Badge } from "@/components/ui/badge"
import { Empty, EmptyContent, EmptyDescription, EmptyHeader, EmptyMedia, EmptyTitle } from "@/components/ui/empty"
import { LoadError } from "@/components/load-error"
import { RememberedEmpty } from "@/components/remembered-empty"
import { TableRowsSkeleton } from "@/components/skeletons"
import { Skeleton } from "@/components/ui/skeleton"
import { Tooltip, TooltipContent, TooltipTrigger } from "@/components/ui/tooltip"
import { copyWithToast } from "@/lib/clipboard"
import { useTimeFormat } from "@/lib/use-time-format"
import { useLastCount } from "@/lib/last-count"
import { cn } from "@/lib/utils"
import { useShellState } from "@/lib/use-shell-state"
import { useViewTotals } from "@/lib/use-view-totals"
import { ListHead, ListTable } from "@/components/list-table"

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

/** Google Photos-style groups: Today, Yesterday, earlier this week, earlier this month, then months. */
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
  return <TerminalList machine={useCurrentMachine()} />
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
  const picked = useUrlValue("view")
  const [view, setView] = useShellState<View>(
    "terminal/terminal-list.tsx:view",
    !tabMachine && picked === "recordings" ? "recordings" : "open",
  )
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

  // Open terminals are current: live ones first, then those whose machine isn't reporting them (shown
  // as last reported). Closed ones group by when they were used.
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

  // The cookie's workspace: known in the browser before the session is (the prerendered shell).
  const workspaceId = useWorkspaceId()
  const remembered = `terminals:${workspaceId}:${scope ?? ""}`
  const offline = groups.find((group) => group.key === "away")?.rows.length ?? 0
  const lastRows = useLastCount(`${remembered}:${view}`, query.data ? shown.length - offline : undefined)
  const lastOffline = useLastCount(`${remembered}:offline`, query.data && view === "open" ? offline : undefined)
  // Running shows only when a visible terminal can say what it runs (an unreachable one can't), so the name gets the
  // room otherwise. The first page is read on the server (terminals/page.tsx); before any data (the static shell) the
  // last visit's answer decides.
  const running = view === "open" && shown.some(({ session }) => session.state === "running")
  const lastQuiet = useLastCount(
    `terminals-quiet:${workspaceId}:${scope ?? ""}`,
    query.data && view === "open" ? Number(!running) : undefined,
  )

  // Whether there were no terminals last time: then the page loads as its empty state, not as a table.
  const lastEmpty = useLastCount(
    `terminals-empty:${workspaceId}:${scope ?? ""}`,
    everything === undefined ? undefined : Number(everything === 0),
  )
  // Recordings are the team's, across machines: only on the Terminals page, where the machine page has its own tab.
  const views = [
    { id: "open" as const, title: "Open", count: counted(openTotal) },
    { id: "closed" as const, title: "Closed", count: counted(closedTotal) },
    ...(tabMachine ? [] : [{ id: "recordings" as const, title: "Recordings" }]),
  ]
  const tabBar = <PageTabs label="Terminals" tabs={views} value={view} onChange={setView} />
  const empty = (
    <section className="flex flex-col gap-6">
      {/* A member with no terminals of their own still reaches the team's recordings. */}
      {!tabMachine && tabBar}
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
  if (view !== "recordings" && !q && (everything === undefined ? lastEmpty === 1 : everything === 0)) return empty

  if (view === "recordings")
    return (
      <section className="flex flex-col gap-6">
        {tabBar}
        <div {...tabPanelProps(view)}>
          <RecordingList />
        </div>
      </section>
    )

  /** The table with or without the Running column. Fixed column widths: loading data (or a long name) never moves them. */
  const table = (running: boolean, body: React.ReactNode) => (
    <ListTable>
      <colgroup>
        <col />
        {!scope && <col className="hidden w-[16%] md:table-column" />}
        {running && <col className="hidden w-[18%] xl:table-column" />}
        <col className="hidden w-[24%] lg:table-column" />
        <col className="hidden w-44 sm:table-column" />
        <col className="w-12" />
      </colgroup>
      <ListHead>
          <th>Terminal</th>
          {!scope && <th className="hidden md:table-cell">Machine</th>}
          {running && <th className="hidden xl:table-cell">Running</th>}
          <th className="hidden lg:table-cell">Folder</th>
          <th className="hidden sm:table-cell">{view === "open" ? "Status" : "Ended"}</th>
          <th className="w-12" aria-label="Actions" />
        </ListHead>
      {body}
    </ListTable>
  )
  const loading = (quiet: boolean) => {
    const running = view === "open" && !quiet
    const rows = (count: number, list: string, offline = false) => (
      <tbody className="divide-y divide-divider border-b border-divider">
        <TableRowsSkeleton
          rows={count}
          list={`terminals:{workspace}:{machine}:${list}`}
          columns={[
            { bar: "w-48", second: "w-32 sm:hidden" },
            !scope && { className: "hidden md:table-cell", bar: "w-20" },
            running && { className: "hidden xl:table-cell", bar: "w-16", empty: offline },
            { className: "hidden lg:table-cell", bar: "w-28", empty: offline },
            { className: "hidden sm:table-cell", bar: "w-24", second: offline ? "w-16" : undefined },
            { empty: true },
          ]}
        />
      </tbody>
    )
    return table(
      running,
      <>
        {rows(lastRows ?? Math.min((view === "open" ? openTotal : closedTotal) ?? 5, terminalPageSize), view)}
        {view === "open" && (
          <>
            {/* Shown only over rows. */}
            <tbody className="[&:not(:has(+tbody>tr))]:hidden">
              <tr>
                <SpanShown scope={Boolean(scope)} running={running}>
                  <GroupLabel label="Offline machines" />
                </SpanShown>
              </tr>
            </tbody>
            {/* With no live row to copy, one of its own. */}
            {rows(lastOffline ?? Number(quiet), "offline", true)}
          </>
        )}
      </>,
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
            (view === "open" && lastQuiet === undefined ? (
              <RememberedEmpty name="terminals-quiet" empty={loading(true)}>
                {loading(false)}
              </RememberedEmpty>
            ) : (
              loading(lastQuiet === 1)
            ))}
          {query.data &&
            table(
              running,
              groups.map((group) => (
                <Fragment key={group.key}>
                  {group.label && (
                    <tbody>
                      <tr>
                        <SpanShown scope={Boolean(scope)} running={running}>
                          <GroupLabel label={group.label} count={group.rows.length} />
                        </SpanShown>
                      </tr>
                    </tbody>
                  )}
                  <tbody className="divide-y divide-divider border-b border-divider">
                    {group.rows.map(({ session, time }) => (
                      <Row
                        key={session.id}
                        session={session}
                        details={told[session.id]}
                        machines={machines}
                        time={time}
                        now={now}
                        showMachine={!scope}
                        showRunning={running}
                      />
                    ))}
                  </tbody>
                </Fragment>
              )),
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
  return everything === undefined && lastEmpty === undefined && query.isPending && !q ? (
    <RememberedEmpty name="terminals-empty" empty={empty}>
      {list}
    </RememberedEmpty>
  ) : (
    list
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
 * Whether anyone is in an open terminal right now: in use means a tab or a `pb` client is connected, idle that it keeps
 * running with nobody in it. Its machine says so; until it does the place is held, and without an answer it is running.
 * Unavailable means the machine isn’t reporting it: offline (`target.status`, with when it was last
 * seen), or online but not answering for it.
 */
function TerminalStatus({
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
  if (details?.participants?.length)
    return (
      <span className="flex items-center gap-2">
        <StatusDot online />
        In use
      </span>
    )
  if (session.state === "unavailable") {
    if (session.target.status !== "offline") return <span className="text-muted-foreground">Machine not answering</span>
    const seen = machines.data?.find((machine) => machine.id === session.target.machine_id)?.last_seen_at
    return (
      <span className="flex flex-col text-muted-foreground">
        <Tooltip>
          <TooltipTrigger render={<span className="w-fit" />}>Machine offline</TooltipTrigger>
          <TooltipContent className="max-w-64">
            The terminal comes back when the machine reconnects, and closes after 30 days offline.
          </TooltipContent>
        </Tooltip>
        {/* The second line holds its place while the machines list (last seen) loads. */}
        {seen ? (
          <span className="text-xs">since {date(seen, now && now - Date.parse(seen) < day ? "time" : "day")}</span>
        ) : (
          machines.isPending && <Skeleton className="my-[3px] h-2.5 w-16" />
        )}
      </span>
    )
  }
  if (details === undefined) return <Skeleton className="h-2.5 w-14" />
  return (
    <span className="flex items-center gap-2">
      <StatusDot online={false} />
      {details?.participants ? "Idle" : "Running"}
    </span>
  )
}

/** A group's name above its rows, like a table section header; the count is a placeholder while loading. */
function GroupLabel({ label, count }: { label: string; count?: number }) {
  return (
    <span className="flex items-center gap-1.5 text-xs text-muted-foreground">
      {label}
      {count === undefined ? <Skeleton className="h-2.5 w-3" /> : <span className="tabular-nums">· {count}</span>}
    </span>
  )
}

/** Why a closed terminal ended (`closed_reason`, absent on terminals closed before the server kept it). */
function closedReason(session: TerminalSession): string | undefined {
  switch (session.closed_reason) {
    case "user_closed":
      // Anyone who may manage it can close it; only the owner's own close is certainly "you".
      return session.role === "owner" ? "Closed by you" : "Closed"
    case "host_closed":
      return "Ended on the machine"
    case "exited":
      return "Program exited"
    case "host_gone":
      return "Gone from the machine"
    case "unreachable_timeout":
      return "Machine unreachable for 30 days"
  }
}

function Row({
  session,
  machines,
  details,
  time: used,
  now,
  showMachine,
  showRunning,
}: {
  session: TerminalSession
  machines: Machines
  /** What its machine says: undefined until it answered, null when it did not. */
  details: TerminalDetails | null | undefined
  time: number
  now: number
  showMachine: boolean
  showRunning: boolean
}) {
  const queryClient = useQueryClient()
  const [closing, setClosing] = useShellState(`terminal/terminal-list.tsx:closing:${session.id}`, false)
  const open = terminalCanAttach(session)
  // Open, but its machine isn't reporting it: nothing to attach to until the machine is back.
  const away = open && session.state === "unavailable"
  const offline = session.target.status === "offline"
  const asking = open && !away && details === undefined
  const name = terminalLabel(session, details)
  // What's running, when the name does not say it already: the program's own window title, or the program.
  const activity = [details?.title, details?.foreground_process].find((said) => said && !name.startsWith(said))
  const href = `/terminals/${encodeURIComponent(session.id)}`
  const time = useTimeFormat()
  const lastUsedLabel =
    used && now > 0
      ? now - used < day
        ? formatRelative(new Date(used).toISOString(), now)
        : time.date(new Date(used).toISOString(), "day")
      : ""

  const close: Entry[] = session.can_manage
    ? [{ kind: "item", label: "Close terminal", icon: PowerIcon, destructive: true, onSelect: () => setClosing(true) }]
    : []
  const entries: Entry[] = away
    ? close
    : open
      ? [
          {
            kind: "item",
            label: "Open in new tab",
            icon: ArrowSquareOutIcon,
            onSelect: () => window.open(href, "_blank", "noopener"),
          },
          // Terminals shared only through a browser link can't be joined from the CLI.
          ...(session.browser_only
            ? []
            : ([
                {
                  kind: "item",
                  label: "Continue in local terminal",
                  icon: TerminalWindowIcon,
                  onSelect: () => void copyWithToast(localCommand(session), "Command", "Run it in your terminal app."),
                },
              ] satisfies Entry[])),
          ...(close.length ? ([{ kind: "separator" }, ...close] satisfies Entry[]) : []),
        ]
      : []

  const row = (actions: React.ReactNode) => (
    <tr
      className={`group relative [&>td]:h-14 [&>td]:px-3 ${open && !away ? "transition-colors hover:bg-surface data-popup-open:bg-surface" : ""}`}
    >
      <td>
        <div className="flex min-w-0 items-center gap-2">
          {open && !away ? (
            // Terminals open in their own tab, like a meeting from a calendar.
            <a
              href={href}
              target="_blank"
              rel="noopener"
              className="truncate-x min-w-0 font-medium trim-cap after:absolute after:inset-0"
            >
              {name}
            </a>
          ) : (
            // A closed terminal's shell is gone, and an unreachable one can't be opened until its machine is back.
            <span className="truncate-x min-w-0 font-medium text-muted-foreground trim-cap">{name}</span>
          )}
          {/* Someone else's terminal; your own need no label. */}
          {session.role !== "owner" && (
            <Badge variant="outline" className="font-normal text-muted-foreground trim-cap">
              {session.role === "viewer" ? "View only" : "Shared"}
            </Badge>
          )}
        </div>
        {/* What the hidden columns say, on a phone. */}
        <div className="mt-1 truncate text-xs text-muted-foreground sm:hidden">
          {showMachine && `${session.target.name} · `}
          {away
            ? offline
              ? "machine offline"
              : "machine not answering"
            : open
              ? details?.participants?.length
                ? "in use"
                : details?.participants
                  ? "idle"
                  : "running"
              : `ended ${lastUsedLabel}`}
        </div>
      </td>
      {showMachine && <td className="hidden truncate md:table-cell">{session.target.name}</td>}
      {/* Unknown stays blank: what an unreachable terminal runs isn't known while its machine is away. */}
      {showRunning && (
        <td className="hidden truncate text-muted-foreground xl:table-cell">
          {away ? "" : asking ? <Skeleton className="h-2.5 w-16" /> : activity}
        </td>
      )}
      <td className="hidden truncate font-mono text-code text-muted-foreground lg:table-cell">
        {asking ? <Skeleton className="h-2.5 w-28" /> : !away && details?.folder}
      </td>
      <td className="hidden whitespace-nowrap text-muted-foreground sm:table-cell">
        {open ? (
          <TerminalStatus session={session} details={details} now={now} machines={machines} />
        ) : closedReason(session) ? (
          <span className="flex flex-col">
            <span>{closedReason(session)}</span>
            <span className="text-xs">{lastUsedLabel}</span>
          </span>
        ) : (
          lastUsedLabel
        )}
      </td>
      <td className="text-right">{actions}</td>
    </tr>
  )

  if (!entries.length) return row(null)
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
 * phone, then Status, Machine, Folder and Running as they appear). One cell spanning every column,
 * hidden ones included, gave the table phantom columns that squeezed the names to "smok…" on a phone.
 */
function SpanShown({ scope, running, children }: { scope: boolean; running: boolean; children: React.ReactNode }) {
  const md = 3 + (scope ? 0 : 1)
  const spans: [string, number][] = [
    ["sm:hidden", 2],
    ["hidden sm:table-cell md:hidden", 3],
    ["hidden md:table-cell lg:hidden", md],
    ["hidden lg:table-cell xl:hidden", md + 1],
    ["hidden xl:table-cell", md + 1 + (running ? 1 : 0)],
  ]
  return spans.map(([display, span]) => (
    <th key={display} colSpan={span} className={cn("px-3 pt-4 pb-2 text-left text-xs font-normal", display)}>
      {children}
    </th>
  ))
}
