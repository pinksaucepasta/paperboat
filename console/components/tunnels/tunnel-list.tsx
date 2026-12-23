"use client"

import { ArrowSquareOutIcon, PlugsIcon, PlusIcon } from "@phosphor-icons/react"
import Link from "next/link"
import { useDeferredValue } from "react"
import { useApiQuery, useWorkspace, type Machine } from "@/lib/api"
import { formatCount } from "@/lib/billing"
import { cursorPageSize } from "@/lib/cursor-pages"
import { addressParts, hostOf, isWebAddress, originLabel, publicationsQuery, tunnelAddress, type Preview, type Tunnel } from "@/lib/tunnels"
import { usePageParam } from "@/lib/use-page-param"
import { useLastCount } from "@/lib/last-count"
import { useNow } from "@/lib/use-now"
import { useShellState } from "@/lib/use-shell-state"
import { cn } from "@/lib/utils"
import { useWorkspaceId } from "@/lib/workspace"
import { CopyText, wholeAddress } from "@/components/copy-button"
import { ListPager } from "@/components/list-pager"
import { ListToolbar, UrlScope, useListScope, useMachineAlias, useUrlFilter } from "@/components/list-toolbar"
import { LoadError } from "@/components/load-error"
import { useCurrentMachine } from "@/components/machine-shell"
import { RememberedEmpty } from "@/components/remembered-empty"
import { RowMenus, type Entry } from "@/components/row-menus"
import { TableRowsSkeleton } from "@/components/skeletons"
import { linkAudience, whoOpens } from "@/components/tunnels/free-browser-gate"
import { AddressText } from "@/components/tunnels/link-page"
import { NewTunnelDialog } from "@/components/tunnels/new-tunnel"
import { usePreviewActions } from "@/components/tunnels/preview-actions"
import { useTunnelActions } from "@/components/tunnels/tunnel-actions"
import { ended, EndedStatus, endsLabel, PreviewStatus, TunnelStatus } from "@/components/tunnels/tunnel-status"
import { Badge } from "@/components/ui/badge"
import { Button } from "@/components/ui/button"
import { Empty, EmptyContent, EmptyDescription, EmptyHeader, EmptyMedia, EmptyTitle } from "@/components/ui/empty"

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
 * Every address that leads to a machine of the workspace, in one list, whichever of the server's two kinds it is: a
 * tunnel, or a preview, which is a tunnel that ends by itself. What runs comes first; the ended ones are shown only
 * when filtered for.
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
  const shown = query.data?.items ?? []
  const counts = query.data?.counts
  const filtered = Boolean(q || state)
  // The cookie's workspace: known in the browser before the session is (the prerendered shell).
  const workspaceId = useWorkspaceId()
  const lastRows = useLastCount(
    `tunnels:${workspaceId}:${scope ?? ""}:${state}`,
    query.data && !q ? shown.length : undefined,
  )
  // Whether there was nothing at all last time, ended ones included: then the page loads as its empty state.
  const everything = counts && counts.live + counts.paused + counts.ended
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
  if (!filtered && (everything === undefined ? query.isPending && lastEmpty === 1 : everything === 0)) return empty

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
                counts ? `${title} ${formatCount(counts[id as State])}` : title,
              ]),
            ),
            onChange: (next) => setState(next ?? ""),
          },
        ]}
      >
        {counts && (
          <span data-tunnel-counts className="text-xs whitespace-nowrap text-muted-foreground tabular-nums max-lg:hidden">
            {formatCount(counts.live)} live{counts.paused > 0 && ` · ${formatCount(counts.paused)} paused`} ·{" "}
            {formatCount(counts.ended)} ended
          </span>
        )}
        {newButton}
      </ListToolbar>
      <div>
        <table className="w-full table-fixed text-sm">
          <colgroup>
            <col />
            <col className="hidden w-36 lg:table-column" />
            <col className="hidden w-44 xl:table-column" />
            <col className="hidden w-52 min-[1400px]:table-column" />
            <col className="hidden w-44 sm:table-column" />
            <col className="w-20" />
          </colgroup>
          <thead className="border-b border-divider text-left text-xs text-muted-foreground">
            <tr className="[&>th]:h-9 [&>th]:px-3 [&>th]:font-normal">
              <th>Address</th>
              <th className="hidden lg:table-cell">Type</th>
              <th className="hidden xl:table-cell">{scope ? "Forwards to" : "Machine"}</th>
              <th className="hidden min-[1400px]:table-cell">Who can open it</th>
              <th className="hidden sm:table-cell">Status</th>
              <th aria-label="Actions" />
            </tr>
          </thead>
          <tbody className="divide-y divide-divider border-b border-divider">
            {query.isPending ? (
              <TableRowsSkeleton
                rows={lastRows ?? 5}
                list="tunnels:{workspace}:{machine}:"
                columns={[
                  { bar: "w-36", second: "w-56", third: "w-40 xl:hidden" },
                  { className: "hidden lg:table-cell", bar: "w-8" },
                  { className: "hidden xl:table-cell", bar: "w-20", second: scope ? undefined : "w-24" },
                  { className: "hidden min-[1400px]:table-cell", bar: "w-32" },
                  { className: "hidden sm:table-cell", bar: "w-16" },
                  { empty: true },
                ]}
              />
            ) : (
              shown.map((link) => {
                const machine = link.kind === "tunnel" ? link.created_by_host_id : link.owner_machine_id
                const machineName = scope ? undefined : (aliasOf(machine) ?? "")
                return link.kind === "tunnel" ? (
                  <TunnelRow key={link.id} tunnel={link} now={now} machineName={machineName} />
                ) : (
                  <PreviewRow key={link.id} preview={link} now={now} machineName={machineName} />
                )
              })
            )}
          </tbody>
        </table>
        {query.data && (
          <ListPager page={query.data.page} size={cursorPageSize} total={query.data.total} go={pages.go} />
        )}
        {query.isError && <LoadError what="tunnels" error={query.error} retry={() => query.refetch()} />}
        {query.isSuccess && shown.length === 0 && (
          <NoRows q={q} state={state} ended={counts?.ended ?? 0} showEnded={() => setState("ended")} />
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
  ended: number
  showEnded: () => void
}) {
  return (
    <div className="flex flex-col items-center gap-3 py-12 text-center text-sm text-muted-foreground">
      <p>{q ? `No tunnels match “${q}”` : state ? `No ${state} tunnels` : "No tunnels running"}</p>
      {!state && ended > 0 && (
        <Button variant="outline" size="sm" onClick={showEnded}>
          Show {formatCount(ended)} ended
        </Button>
      )}
    </div>
  )
}

const typeNames: Record<string, string> = { http: "Web", https: "Web", h2c: "Web", unix: "Web", tls: "TLS", tcp: "TCP", udp: "UDP", file: "File" }

/** What it serves: "Web", "TCP", or "TCP + UDP" for one that does both. */
const typeOf = (link: Tunnel | Preview) =>
  (link.kind === "tunnel" && link.protocols?.length ? link.protocols : [link.target?.scheme ?? "http"])
    .map((each) => typeNames[each] ?? each)
    .join(" + ")

type RowProps = { now: number; machineName?: React.ReactNode }

function TunnelRow({ tunnel, ...props }: RowProps & { tunnel: Tunnel }) {
  const status = <TunnelStatus tunnel={tunnel} />
  const expired = Boolean(tunnel.expires_at) && Date.parse(tunnel.expires_at!) < props.now
  return (
    <Row
      {...props}
      {...useTunnelActions(tunnel)}
      link={tunnel}
      name={tunnel.name}
      address={tunnelAddress(tunnel)}
      href={`/tunnels/${encodeURIComponent(tunnel.id)}`}
      // The type is beside it: no tcp:// here.
      target={tunnel.target ? originLabel(tunnel.target).replace(/^(tcp|udp):\/\//, "") : "No routes"}
      moreRoutes={(tunnel.route_count ?? 0) - 1}
      status={status}
      open={tunnel.desired_state === "active" && !expired}
    />
  )
}

function PreviewRow({ preview, ...props }: RowProps & { preview: Preview }) {
  const live = !ended(preview, props.now)
  const target = originLabel(preview.target)
  return (
    <Row
      {...props}
      {...usePreviewActions(preview, live)}
      link={preview}
      // It has no name of its own: the word that starts its address, or what it led to once the address is gone.
      name={(live && addressParts(preview.endpoint).label) || target}
      address={live ? preview.endpoint : ""}
      href={`/previews/${encodeURIComponent(preview.id)}`}
      target={target}
      status={live ? <PreviewStatus preview={preview} /> : <EndedStatus />}
      open={live}
    />
  )
}

/** The one row both kinds share: its name opens its page, its address copies itself, and Open sits beside the menu. */
function Row({
  link,
  now,
  name,
  address,
  href,
  machineName,
  target,
  moreRoutes = 0,
  status,
  open,
  entries,
  dialogs,
}: RowProps & {
  link: Tunnel | Preview
  name: string
  /** Empty once a preview ended: the server sends none. */
  address: string
  href: string
  target: string
  /** How many routes it has besides the one to `target`. */
  moreRoutes?: number
  status: React.ReactNode
  /** Whether its address is meant to answer now. */
  open: boolean
  entries: Entry[]
  dialogs: React.ReactNode
}) {
  const ends = endsLabel(link, now)
  const type = typeOf(link)
  return (
    <RowMenus
      label={`Actions for ${name}`}
      action={
        open && isWebAddress(address)
          ? {
              label: `Open ${name}`,
              icon: ArrowSquareOutIcon,
              onSelect: () => window.open(address, "_blank", "noopener"),
            }
          : undefined
      }
      entries={entries}
      dialogs={dialogs}
      row={(actions) => (
        <tr
          data-type={type}
          className="group relative transition-colors hover:bg-surface data-popup-open:bg-surface [&>td]:h-14 [&>td]:px-3 [&>td]:py-2"
        >
          <td>
            <div className="flex min-w-0 flex-col items-start">
              <span className="flex h-[1lh] max-w-full items-center gap-2">
                <Link
                  href={href}
                  className={`truncate-x rounded-sm font-medium outline-none trim-cap after:absolute after:inset-0 focus-visible:ring-2 focus-visible:ring-ring/30 ${open ? "" : "text-muted-foreground"}`}
                >
                  {name}
                </Link>
                {/* What the hidden columns say, as short as a narrow window needs. */}
                {type !== "Web" && (
                  <Badge variant="outline" className="font-normal text-muted-foreground trim-cap lg:hidden">
                    {type}
                  </Badge>
                )}
                {(open || address) && linkAudience(link) !== "anyone" && (
                  <Badge variant="outline" className="font-normal text-muted-foreground trim-cap min-[1400px]:hidden">
                    {whoOpens(link).label}
                  </Badge>
                )}
              </span>
              {address && (
                <CopyText
                  value={hostOf(address)}
                  // The port is at the end, and nobody gets there without it: such an address wraps.
                  className={cn("font-mono text-xs text-muted-foreground", !isWebAddress(address) && wholeAddress)}
                >
                  {!isWebAddress(address) && <AddressText value={address} />}
                </CopyText>
              )}
              <span className="flex max-w-full items-center gap-1.5 text-xs text-muted-foreground xl:hidden">
                <span className="shrink-0 sm:hidden">{status}</span>
                {ends && (
                  <span className="shrink-0 lg:hidden">
                    <span className="sm:hidden">· </span>
                    {ends}
                  </span>
                )}
                <span className="truncate">
                  <span className={ends ? "lg:hidden" : "sm:hidden"}>· </span>
                  {machineName ?? target}
                </span>
              </span>
            </div>
          </td>
          <td className="hidden lg:table-cell">
            {type}
            {ends && <span className="block truncate text-xs text-muted-foreground">{ends}</span>}
          </td>
          <td className="hidden xl:table-cell">
            {machineName !== undefined && <span className="block truncate">{machineName}</span>}
            <span className="flex items-center gap-1.5 font-mono text-xs text-muted-foreground">
              <span className="truncate" title={target}>
                {target}
              </span>
              {moreRoutes > 0 && <span className="shrink-0">+{moreRoutes}</span>}
            </span>
          </td>
          {/* Nobody can open what has ended. */}
          <td className="hidden truncate text-muted-foreground min-[1400px]:table-cell" title={whoOpens(link).label}>
            {(open || address) && whoOpens(link).label}
          </td>
          <td className="hidden whitespace-nowrap text-muted-foreground sm:table-cell">{status}</td>
          <td className="text-right">{actions}</td>
        </tr>
      )}
    />
  )
}
