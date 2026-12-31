"use client"

import { WithDot } from "@/components/status-dot"
import { PlugsIcon, PlusIcon } from "@phosphor-icons/react"
import Link from "next/link"
import { useDeferredValue } from "react"
import { meQuery, useApiQuery, useWorkspace, type Machine } from "@/lib/api"
import { cursorPageSize } from "@/lib/cursor-pages"
import { endedTunnelsQuery, hostOf, originLabel, publicationsQuery, tunnelAddress, type Tunnel } from "@/lib/tunnels"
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
import { PageTabs, tabPanelProps } from "@/components/page-tabs"
import { RowMenus } from "@/components/row-menus"
import { linkAudience, madeBy, whoOpens } from "@/components/tunnels/free-browser-gate"
import { NewTunnelDialog } from "@/components/tunnels/new-tunnel"
import { useTunnelActions } from "@/components/tunnels/tunnel-actions"
import { endsLabel, isOver, TunnelDot, tunnelStatusCell, tunnelWords } from "@/components/tunnels/tunnel-status"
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
 * Every address that leads to a machine of the workspace, split into Live, Paused and Ended tabs with each count.
 * Opens on Live; the big empty state shows only when all three are 0.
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
  const who = (tunnel: Tunnel) => whoOpens(tunnel, me !== undefined && me.id !== madeBy(tunnel)).label
  const [search, setSearch] = useUrlFilter("q", "")
  const [wantedState, setState] = useUrlFilter("state", "live")
  const state: State = wantedState in states ? (wantedState as State) : "live"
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
  const filtered = Boolean(q)
  // The cookie's workspace: known in the browser before the session is (the prerendered shell).
  const workspaceId = useWorkspaceId()
  const lastLive = useLastCount(
    `tunnels-count:${workspaceId}:${scope ?? ""}:live`,
    q ? undefined : query.data?.counts.live,
  )
  const lastPaused = useLastCount(
    `tunnels-count:${workspaceId}:${scope ?? ""}:paused`,
    q ? undefined : query.data?.counts.paused,
  )
  const lastEnded = useLastCount(`tunnels-count:${workspaceId}:${scope ?? ""}:ended`, q ? undefined : ended)
  const counts: Record<State, number | undefined> = {
    live: query.data?.counts.live ?? (q ? undefined : lastLive),
    paused: query.data?.counts.paused ?? (q ? undefined : lastPaused),
    ended: ended ?? (q ? undefined : lastEnded),
  }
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
    <section className="flex flex-col gap-6">
      <PageTabs
        id="tunnels"
        label="Tunnels"
        value={state}
        onChange={setState}
        tabs={(Object.entries(states) as [State, string][]).map(([id, title]) => ({
          id,
          title,
          count: counts[id],
        }))}
      />
      <div {...tabPanelProps(state, "tunnels")} className="flex flex-col gap-3">
        <ListToolbar search={{ value: search, onChange: setSearch, placeholder: "Search tunnels" }}>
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
                className:
                  state === "ended"
                    ? "hidden w-[24%] lg:table-cell xl:w-[25%] min-[1400px]:w-[36%]"
                    : "hidden w-[24%] lg:table-cell xl:w-[25%] min-[1400px]:w-[21%]",
                bar: "w-48",
                cell: (tunnel) => {
                  const address = tunnelAddress(tunnel)
                  if (!address) return null
                  if (state === "ended" || isOver(tunnel, now)) {
                    const host = hostOf(address)
                    return (
                      <span className="block truncate font-mono text-xs text-muted-foreground" title={host}>
                        {host}
                      </span>
                    )
                  }
                  return (
                    <CopyText
                      value={hostOf(address)}
                      title={hostOf(address)}
                      className="font-mono text-xs text-muted-foreground"
                    />
                  )
                },
              },
              {
                header: "Type",
                className: "hidden w-28 xl:table-cell xl:w-[10%] min-[1400px]:w-[9%]",
                cellClassName: "whitespace-nowrap text-foreground",
                bar: "w-8",
                cell: typeOf,
              },
              scope
                ? {
                    header: "Forwards to",
                    className: "hidden w-28 xl:table-cell xl:w-[13%] min-[1400px]:w-[11%]",
                    bar: "w-20",
                    cell: (tunnel) => (
                      <span className="block truncate font-mono text-xs" title={forwardsTo(tunnel)}>
                        {forwardsTo(tunnel)}
                      </span>
                    ),
                  }
                : {
                    header: "Machine",
                    className: "hidden w-28 xl:table-cell xl:w-[13%] min-[1400px]:w-[11%]",
                    cellClassName: "text-foreground",
                    bar: "w-20",
                    cell: (tunnel) => aliasOf(tunnel.created_by_host_id),
                  },
              state !== "ended" && {
                header: "Who can open it",
                className: "hidden w-52 min-[1400px]:table-cell min-[1400px]:w-[15%]",
                cellClassName: "py-2",
                bar: "w-32",
                // Nobody can open what has ended.
                cell: (tunnel) =>
                  !isOver(tunnel, now) && (
                    <span className="block truncate" title={who(tunnel)}>
                      {who(tunnel)}
                    </span>
                  ),
              },
              {
                header: "Status",
                className: "hidden w-56 sm:table-cell xl:w-[19%] min-[1400px]:w-[16%]",
                bar: "w-16",
                cell: (tunnel) => {
                  const over = isOver(tunnel, now)
                  const words = tunnelWords(tunnel, over)
                  const ends = endsLabel(tunnel, now)
                  const text = tunnelStatusCell(tunnel, now)
                  return (
                    <span
                      className="block truncate text-muted-foreground"
                      title={words && ends ? `${words} · ${ends}` : text}
                    >
                      {text}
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
            <NoRows q={q} state={state} action={!q && state === "live" ? newButton : undefined} />
          )}
        </div>
      </div>
    </section>
  )
  return lastEmpty === undefined && query.isPending && !filtered && state === "live" ? (
    <RememberedEmpty name="tunnels-empty" empty={empty}>
      {list}
    </RememberedEmpty>
  ) : (
    list
  )
}

/** Why there is no row in the current tab. */
function NoRows({ q, state, action }: { q: string; state: State; action?: React.ReactNode }) {
  return (
    <div className="flex flex-col items-center gap-3 py-12 text-center text-sm text-muted-foreground">
      <p>{q ? `No tunnels match “${q}”` : `No ${state} tunnels`}</p>
      {action}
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
    <span className="flex min-w-0 items-center gap-2">
      <WithDot capitals dot={<TunnelDot tunnel={tunnel} over={isOver(tunnel, now)} />}>
        <Link
          href={`/tunnels/${encodeURIComponent(tunnel.id)}`}
          className={`truncate-x rounded-sm font-medium outline-none trim-cap after:absolute after:inset-0 focus-visible:ring-2 focus-visible:ring-ring/30 ${open ? "" : "text-muted-foreground"}`}
        >
          {tunnel.name}
        </Link>
      </WithDot>
      {type !== "Web" && (
        <Badge variant="outline" className="font-normal text-muted-foreground trim-cap xl:hidden">
          {type}
        </Badge>
      )}
      {!isOver(tunnel, now) && linkAudience(tunnel) !== "anyone" && (
        <Badge
          variant="outline"
          title={who}
          className={cn(
            "font-normal text-muted-foreground trim-cap min-[1400px]:hidden",
            // The long answer gives way to the name, cut; whole on hover.
            tunnel.open_to_access_rules && "min-w-0 shrink justify-start",
          )}
        >
          <span className="truncate">{who}</span>
        </Badge>
      )}
    </span>
  )
}

function TunnelMenu({ tunnel, row }: { tunnel: Tunnel; row: (actions: React.ReactNode) => React.ReactElement }) {
  const { entries, dialogs } = useTunnelActions(tunnel)
  return <RowMenus label={`Actions for ${tunnel.name}`} entries={entries} dialogs={dialogs} row={row} />
}
