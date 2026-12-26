"use client"

import { PlugsIcon, PlusIcon } from "@phosphor-icons/react"
import Link from "next/link"
import { useDeferredValue } from "react"
import { meQuery, useApiQuery, useWorkspace, type Machine } from "@/lib/api"
import { formatCount } from "@/lib/format"
import { cursorPageSize } from "@/lib/cursor-pages"
import {
  endedTunnelsQuery,
  hostOf,
  isTemporary,
  originLabel,
  publicationsQuery,
  tunnelAddress,
  type Tunnel,
} from "@/lib/tunnels"
import { usePageParam } from "@/lib/use-page-param"
import { useLastCount } from "@/lib/last-count"
import { useNow } from "@/lib/use-now"
import { cn } from "@/lib/utils"
import { useShellState } from "@/lib/use-shell-state"
import { useWorkspaceId } from "@/lib/workspace"
import { CopyText } from "@/components/copy-button"
import { ListPager } from "@/components/list-pager"
import { useListScope, useMachineAlias } from "@/components/list-scope"
import { ListToolbar, UrlScope, useUrlFilter } from "@/components/list-toolbar"
import { LoadError } from "@/components/load-error"
import { useCurrentMachine } from "@/components/machine-shell"
import { RememberedEmpty } from "@/components/remembered-empty"
import { RowMenus } from "@/components/row-menus"
import { linkAudience, whoOpens } from "@/components/tunnels/free-browser-gate"
import { NewTunnelDialog } from "@/components/tunnels/new-tunnel"
import { useTunnelActions } from "@/components/tunnels/tunnel-actions"
import { endsLabel, isOver, TunnelDot, tunnelWords } from "@/components/tunnels/tunnel-status"
import { Badge } from "@/components/ui/badge"
import { Button } from "@/components/button"
import { Empty, EmptyContent, EmptyDescription, EmptyHeader, EmptyMedia, EmptyTitle } from "@/components/ui/empty"
import { Table } from "@/components/data-table"

const states = { live: "Live", paused: "Paused", ended: "Ended" }
type State = keyof typeof states

/** The machine page's Tunnels tab. */
export function MachineTunnels() {
  const machine = useCurrentMachine()
  return (
    <UrlScope>
      <TunnelList machine={machine} />
    </UrlScope>
  )
}

/**
 * Every address that leads to a machine of the workspace, in one list, temporary or lasting. What runs comes first; the
 * ended ones are shown only when filtered for.
 */
export function TunnelList({ machine: tabMachine }: { machine?: Machine }) {
  const { machine } = useListScope(tabMachine)
  const [creating, setCreating] = useShellState("tunnels/tunnel-list.tsx:creating", false)
  // Beside the page, not inside it: the first tunnel turns the empty state into the list, which would otherwise
  // unmount the dialog that is following that tunnel.
  return (
    <>
      <TunnelListBody machine={tabMachine} onNew={() => setCreating(true)} />
      {creating && <NewTunnelDialog machine={machine} onClose={() => setCreating(false)} />}
    </>
  )
}

function TunnelListBody({ machine: tabMachine, onNew }: { machine?: Machine; onNew: () => void }) {
  const workspace = useWorkspace()
  const { scope, machine } = useListScope(tabMachine)
  const aliasOf = useMachineAlias()
  const now = useNow(30_000)
  const me = useApiQuery(meQuery).data
  const who = (tunnel: Tunnel) => whoOpens(tunnel, me !== undefined && me.id !== tunnel.account_id).label
  const [search, setSearch] = useUrlFilter("q", "")
  const [wantedState, setState] = useUrlFilter("state", "")
  const state = wantedState in states ? (wantedState as State) : ""
  const q = useDeferredValue(search.trim())
  const pages = usePageParam(`${q}|${state}|${scope ?? ""}`)
  const query = useApiQuery({
    ...publicationsQuery({
      workspace: workspace?.id ?? "",
      q,
      page: pages.page,
      state,
      machine: scope ?? undefined,
    }),
    enabled: Boolean(workspace),
  })
  const { data: ended, isPending: endedPending } = useApiQuery({
    ...endedTunnelsQuery({ workspace: workspace?.id ?? "", q, machine: scope ?? undefined }),
    enabled: Boolean(workspace),
  })
  const shown = query.data?.items ?? []
  const counts: Partial<Record<State, number>> = { ...query.data?.counts, ended }
  const filtered = Boolean(q || state)
  // The cookie's workspace: known in the browser before the session is (the prerendered shell).
  const workspaceId = useWorkspaceId()
  const lastRows = useLastCount(
    `tunnels:${workspaceId}:${scope ?? ""}:${state}`,
    query.data && !q ? shown.length : undefined,
  )
  // Whether there was nothing at all last time, ended ones included: then the page loads as its empty state.
  const current = query.data && query.data.counts.live + query.data.counts.paused
  const everything = current === 0 ? ended : current
  // Nothing runs, and whether anything ended is not known yet: the list or its empty state.
  const undecided = !filtered && current === 0 && endedPending
  const lastEmpty = useLastCount(
    `tunnels-empty:${workspaceId}:${scope ?? ""}`,
    filtered || everything === undefined ? undefined : Number(everything === 0),
  )
  const newButton = (
    <Button size="lg" onClick={onNew}>
      <PlusIcon data-icon="inline-start" />
      New tunnel
    </Button>
  )
  const empty = (
    <Empty className="py-16">
      <EmptyHeader>
        <EmptyMedia variant="icon">
          <PlugsIcon />
        </EmptyMedia>
        <EmptyTitle>No tunnels yet</EmptyTitle>
        <EmptyDescription>
          Give an app on {machine ? machine.alias : "a machine"} a public address, for an hour or for good.
        </EmptyDescription>
      </EmptyHeader>
      <EmptyContent>{newButton}</EmptyContent>
    </Empty>
  )
  if (!filtered && (everything === undefined ? (query.isPending || undecided) && lastEmpty === 1 : everything === 0))
    return empty

  const list = (
    <section className="flex flex-col gap-3">
      <ListToolbar
        search={{ value: search, onChange: setSearch, placeholder: "Search tunnels" }}
        filters={[
          {
            key: "state",
            label: "Status",
            value: state || undefined,
            options: Object.fromEntries(
              Object.entries(states).map(([id, title]) => [
                id,
                counts[id as State] === undefined ? title : `${title} ${formatCount(counts[id as State]!)}`,
              ]),
            ),
            onChange: (next) => setState(next ?? ""),
          },
        ]}
      >
        {query.data && (
          <span
            data-tunnel-counts
            className="min-w-52 text-xs whitespace-nowrap text-muted-foreground tabular-nums max-lg:hidden"
          >
            {formatCount(query.data.counts.live)} live
            {query.data.counts.paused > 0 && ` · ${formatCount(query.data.counts.paused)} paused`}
            {ended !== undefined && ` · ${formatCount(ended)} ended`}
          </span>
        )}
        {newButton}
      </ListToolbar>
      <div>
        <Table
          lastLine
          items={query.isPending || undecided ? undefined : shown}
          rowKey={(tunnel) => tunnel.id}
          rowProps={(tunnel) => ({ "data-type": typeOf(tunnel) })}
          menu={(tunnel, draw) => <TunnelMenu tunnel={tunnel} row={draw} />}
          menuClassName="w-14"
          placeholders={lastRows ?? 5}
          countKey="tunnels:{workspace}:{machine}:"
          columns={[
            {
              header: "Tunnel",
              cellClassName: "py-2",
              bar: "w-36",
              cell: (tunnel) => <TunnelName tunnel={tunnel} who={who(tunnel)} />,
            },
            {
              header: "Address",
              className: "hidden w-[24%] lg:table-cell",
              bar: "w-48",
              cell: (tunnel) => {
                const address = shownAddress(tunnel, now)
                return (
                  address && (
                    <CopyText
                      value={hostOf(address)}
                      title={hostOf(address)}
                      className="font-mono text-xs text-muted-foreground"
                    />
                  )
                )
              },
            },
            {
              header: "Type",
              className: "hidden w-24 xl:table-cell",
              cellClassName: "whitespace-nowrap text-foreground",
              bar: "w-8",
              cell: typeOf,
            },
            scope
              ? {
                  header: "Forwards to",
                  className: "hidden w-28 xl:table-cell",
                  bar: "w-20",
                  cell: (tunnel) => (
                    <span className="block truncate font-mono text-xs" title={forwardsTo(tunnel)}>
                      {forwardsTo(tunnel)}
                    </span>
                  ),
                }
              : {
                  header: "Machine",
                  className: "hidden w-28 xl:table-cell",
                  cellClassName: "text-foreground",
                  bar: "w-20",
                  cell: (tunnel) => aliasOf(tunnel.created_by_host_id),
                },
            {
              header: "Who can open it",
              className: "hidden w-52 min-[1400px]:table-cell",
              cellClassName: "py-2",
              bar: "w-32",
              // Nobody can open what has ended.
              cell: (tunnel) =>
                (isOpen(tunnel, now) || shownAddress(tunnel, now)) && (
                  <span
                    className={cn("block", tunnel.open_to_access_rules ? "whitespace-normal" : "truncate")}
                    title={who(tunnel)}
                  >
                    {who(tunnel)}
                  </span>
                ),
            },
            {
              header: "Status",
              className: "hidden w-56 sm:table-cell",
              bar: "w-16",
              cell: (tunnel) => {
                const words = tunnelWords(tunnel, isOver(tunnel, now))
                const ends = endsLabel(tunnel, now)
                return (
                  <span
                    className={cn("block", tunnel.paused_by_plan ? "whitespace-normal" : "truncate")}
                    title={words && ends ? `${words} · ${ends}` : (words ?? ends)}
                  >
                    {words ?? ends}
                  </span>
                )
              },
            },
          ]}
        />
        {query.data && (
          <ListPager page={query.data.page} size={cursorPageSize} total={query.data.total} go={pages.go} />
        )}
        {query.isError && <LoadError what="tunnels" error={query.error} retry={() => query.refetch()} />}
        {query.isSuccess && !undecided && shown.length === 0 && (
          <NoRows q={q} state={state} ended={ended} showEnded={() => setState("ended")} />
        )}
      </div>
    </section>
  )
  return lastEmpty === undefined && query.isPending && !filtered ? (
    <RememberedEmpty name="tunnels-empty" empty={empty}>
      {list}
    </RememberedEmpty>
  ) : (
    list
  )
}

/** Why there is no row, and the ended ones that are left out unless asked for. */
function NoRows({
  q,
  state,
  ended,
  showEnded,
}: {
  q: string
  state: State | ""
  /** Unknown until its own request answers, or when that failed. */
  ended?: number
  showEnded: () => void
}) {
  return (
    <div className="flex flex-col items-center gap-3 py-12 text-center text-sm text-muted-foreground">
      <p>{q ? `No tunnels match “${q}”` : state ? `No ${state} tunnels` : "No tunnels running"}</p>
      {!state && ended !== 0 && (
        <Button variant="secondary" onClick={showEnded}>
          Show {ended === undefined ? "" : `${formatCount(ended)} `}ended
        </Button>
      )}
    </div>
  )
}

const typeNames: Record<string, string> = {
  http: "Web",
  https: "Web",
  h2c: "Web",
  unix: "Web",
  tls: "TLS",
  tcp: "TCP",
  udp: "UDP",
  file: "File",
}

/** What it serves: "Web", "TCP", or "TCP + UDP" for one that does both. */
const typeOf = (tunnel: Tunnel) =>
  // A shared file is served over http too.
  (tunnel.protocols?.length && tunnel.target?.scheme !== "file" ? tunnel.protocols : [tunnel.target?.scheme ?? "http"])
    .map((each) => typeNames[each] ?? each)
    .join(" + ")

/** Its address, unless it is over: the server sends none once a temporary one ended. */
const shownAddress = (tunnel: Tunnel, now: number) =>
  isTemporary(tunnel) && isOver(tunnel, now) ? "" : tunnelAddress(tunnel)

/** Whether its address is meant to answer now. */
const isOpen = (tunnel: Tunnel, now: number) => tunnel.desired_state === "active" && !isOver(tunnel, now)

function forwardsTo({ target, route_count = 0 }: Tunnel) {
  // The type is beside it: no tcp:// here.
  const first = target ? originLabel(target).replace(/^(tcp|udp):\/\//, "") : "No routes"
  return route_count > 1 ? `${first} +${route_count - 1}` : first
}

/** A tunnel's name, which opens its page, and what the hidden columns say, as short as a narrow window needs. */
function TunnelName({ tunnel, who }: { tunnel: Tunnel; who: string }) {
  const now = useNow(30_000)
  const open = isOpen(tunnel, now)
  const type = typeOf(tunnel)
  return (
    // The long answer goes on a line of its own, whole.
    <span className={cn("flex min-w-0 items-center gap-2", tunnel.open_to_access_rules && "max-[1399px]:flex-wrap")}>
      <Link
        href={`/tunnels/${encodeURIComponent(tunnel.id)}`}
        className={`truncate-x rounded-sm font-medium outline-none trim-cap after:absolute after:inset-0 focus-visible:ring-2 focus-visible:ring-ring/30 ${open ? "" : "text-muted-foreground"}`}
      >
        {tunnel.name}
      </Link>
      <TunnelDot tunnel={tunnel} over={isOver(tunnel, now)} />
      {type !== "Web" && (
        <Badge variant="outline" className="font-normal text-muted-foreground trim-cap xl:hidden">
          {type}
        </Badge>
      )}
      {(open || shownAddress(tunnel, now)) && linkAudience(tunnel) !== "anyone" && (
        <Badge
          variant="outline"
          className={cn(
            "font-normal text-muted-foreground min-[1400px]:hidden",
            tunnel.open_to_access_rules ? "h-auto max-w-full justify-start text-left whitespace-normal" : "trim-cap",
          )}
        >
          {who}
        </Badge>
      )}
    </span>
  )
}

function TunnelMenu({ tunnel, row }: { tunnel: Tunnel; row: (actions: React.ReactNode) => React.ReactElement }) {
  const { entries, dialogs } = useTunnelActions(tunnel)
  return <RowMenus label={`Actions for ${tunnel.name}`} entries={entries} dialogs={dialogs} row={row} />
}
