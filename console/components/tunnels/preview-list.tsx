"use client"

import { CopyIcon, EyeIcon, InfoIcon, MagnifyingGlassIcon, PushPinIcon, StopIcon } from "@phosphor-icons/react"
import { useQueryClient } from "@tanstack/react-query"
import { useDeferredValue } from "react"
import { toast } from "sonner"
import { useApiQuery, useWorkspace, type Machine } from "@/lib/api"
import { cursorPageSize } from "@/lib/cursor-pages"
import {
  canMakePermanent,
  tunnelKeys,
  hostOf,
  originLabel,
  previewTotalQuery,
  previewQuery,
  previewsPageQuery,
  stopPreview,
  type Preview,
} from "@/lib/tunnels"
import { usePageParam } from "@/lib/use-page-param"
import { ListPager } from "@/components/list-pager"
import { formatCount } from "@/lib/billing"
import { formatRelative } from "@/lib/format"
import { useNow } from "@/lib/use-now"
import { MakePermanentDialog } from "@/components/tunnels/make-permanent"
import { NewPreviewButton, NewPreviewDialog } from "@/components/tunnels/new-preview"
import { ConfirmAction, ListToolbar, useListScope, useMachineAlias } from "@/components/list-toolbar"
import { TunnelTabs } from "@/components/tunnels/tunnel-tabs"
import { useCurrentMachine } from "@/components/machine-shell"
import { StatusDot } from "@/components/machine-status"
import { RowMenus, type Entry } from "@/components/row-menus"
import { Badge } from "@/components/ui/badge"
import { Empty, EmptyContent, EmptyDescription, EmptyHeader, EmptyMedia, EmptyTitle } from "@/components/ui/empty"
import { LoadError } from "@/components/load-error"
import { TableRowsSkeleton } from "@/components/skeletons"
import { copyWithToast } from "@/lib/clipboard"
import { useLastCount } from "@/lib/last-count"
import { RememberedEmpty } from "@/components/remembered-empty"
import { useWorkspaceId } from "@/lib/workspace"
import { useShellState } from "@/lib/use-shell-state"
import { useViewTotals } from "@/lib/use-view-totals"

type View = "live" | "ended"

/** Stopped, expired, owner lost (`owner_disconnected` is terminal), past its deadline, or the server says its lease ended. */
export const ended = (preview: Preview, now: number) =>
  preview.endpoint_state === "ended" ||
  preview.state === "expired" ||
  preview.state === "stopped" ||
  preview.state === "owner_disconnected" ||
  Date.parse(preview.user_deadline ?? preview.lease_deadline) < now

/**
 * When a preview ends: at the time limit it was given, otherwise when it is stopped. Its lease deadline is only how long
 * it outlives a machine that went silent, and is renewed all the time.
 */
const endsLabel = (preview: Preview, now: number) =>
  preview.user_deadline ? formatRelative(preview.user_deadline, now) : "When stopped"

/** When an ended preview stopped: its last renewal, or its deadline when it ran out. */
function endedAt(preview: Preview) {
  return preview.last_renewed_at ?? preview.user_deadline ?? preview.lease_deadline
}

/**
 * Whether a live preview answers. The address only works once the edge route and the machine's
 * connection are both ready, and then only while the app on the machine is listening.
 */
export function PreviewStatus({ preview }: { preview: Preview }) {
  const [online, label] =
    preview.state === "owner_disconnected"
      ? [false, "Machine disconnected"]
      : preview.state === "origin_unavailable"
        ? [false, "App not responding"]
        : preview.state !== "ready"
          ? [false, "Starting"]
          : preview.edge_state === "down" || preview.edge_state === "degraded"
            ? [false, "Edge trouble"]
            : [true, "Live"]
  return (
    <span className="flex items-center gap-2">
      <StatusDot online={online} />
      {label}
    </span>
  )
}

/** The previews of a machine page's Tunnels tab. */
export function MachinePreviews() {
  return <PreviewList machine={useCurrentMachine()} />
}

/**
 * Temporary public addresses for things running on machines (ngrok-style): the address is
 * generated, it lives as long as its command or time limit, and stopping it is the only edit.
 */
export function PreviewList({ machine: tabMachine }: { machine?: Machine }) {
  const { machine } = useListScope(tabMachine)
  const [creating, setCreating] = useShellState("tunnels/preview-list.tsx:creating", false)
  // The dialog sits beside the page, not inside it: the first preview turns the empty state into the list,
  // which would otherwise unmount the dialog that is following that preview (P9: never showed it live).
  return (
    <div className="flex flex-col gap-6">
      <TunnelTabs value="previews" machine={tabMachine} />
      <PreviewListBody machine={tabMachine} onNew={() => setCreating(true)} />
      {creating && <NewPreviewDialog machine={machine} onClose={() => setCreating(false)} />}
    </div>
  )
}

function PreviewListBody({ machine: tabMachine, onNew }: { machine?: Machine; onNew: () => void }) {
  const workspace = useWorkspace()
  const { scope, machine } = useListScope(tabMachine)
  const aliasOf = useMachineAlias()
  const now = useNow(30_000)
  const [view, setView] = useShellState<View>("tunnels/preview-list.tsx:view", "live")
  const [search, setSearch] = useShellState("tunnels/preview-list.tsx:search", "")
  const q = useDeferredValue(search.trim())
  const ws = workspace?.id ?? ""
  const pages = usePageParam(`${view}|${q}|${scope ?? ""}`)
  const query = useApiQuery({
    ...previewsPageQuery({ workspace: ws, ended: view === "ended", q, page: pages.page, machine: scope ?? undefined }),
    enabled: Boolean(workspace),
  })
  const shown = query.data?.items ?? []
  const [live, over] = useViewTotals(
    [previewTotalQuery(ws, false, scope ?? undefined), previewTotalQuery(ws, true, scope ?? undefined)],
    view === "live" ? 0 : 1,
    query,
    { searching: q !== "", enabled: Boolean(workspace) },
  )
  const counted = (title: string, count?: number) => (count === undefined ? title : `${title} ${formatCount(count)}`)
  const total = live === undefined || over === undefined ? undefined : live + over
  // The cookie's workspace: known in the browser before the session is (the prerendered shell).
  const workspaceId = useWorkspaceId()
  const lastRows = useLastCount(`previews:${workspaceId}:${scope ?? ""}:${view}`, query.data ? shown.length : undefined)

  // Whether there were no previews last time: then the page loads as its empty state, not as a table.
  const lastEmpty = useLastCount(
    `previews-empty:${workspaceId}:${scope ?? ""}`,
    total === undefined ? undefined : Number(total === 0),
  )
  const empty = (
    <Empty className="py-16">
      <EmptyHeader>
        <EmptyMedia variant="icon">
          <EyeIcon />
        </EmptyMedia>
        <EmptyTitle>No previews yet</EmptyTitle>
        <EmptyDescription>
          Share a dev server on {machine ? machine.alias : "a machine"} at a temporary address.
        </EmptyDescription>
      </EmptyHeader>
      <EmptyContent className="flex-row justify-center">
        <NewPreviewButton machine={machine} onOpen={onNew} />
      </EmptyContent>
    </Empty>
  )
  if ((total === undefined ? lastEmpty === 1 : total === 0) && !q) return empty
  const remembered = lastEmpty === undefined && total === undefined && !q

  const list = (
    <section className="flex flex-col gap-3">
      <ListToolbar
        search={{ value: search, onChange: setSearch, placeholder: "Search previews" }}
        filters={[
          {
            key: "state",
            label: "Status",
            value: view === "ended" ? view : undefined,
            initial: "live",
            options: { live: counted("Live", live), ended: counted("Ended", over) },
            onChange: (next) => setView(next === "ended" ? next : "live"),
          },
        ]}
      >
        {live !== undefined && over !== undefined && (
          <span data-preview-counts className="text-xs whitespace-nowrap text-muted-foreground tabular-nums">
            {formatCount(live)} live · {formatCount(over)} ended
          </span>
        )}
        <NewPreviewButton machine={machine} onOpen={onNew} />
      </ListToolbar>
      <div>
        <table className="w-full table-fixed text-sm">
          <colgroup>
            <col />
            {!scope && <col className="hidden w-[14%] md:table-column" />}
            {view === "live" && <col className="hidden w-[18%] lg:table-column" />}
            <col className="hidden w-[14%] sm:table-column" />
            {view === "live" && <col className="hidden w-[18%] md:table-column" />}
            <col className="w-12" />
          </colgroup>
          <thead className="border-b border-divider text-left text-xs text-muted-foreground">
            <tr className="[&>th]:h-9 [&>th]:px-3 [&>th]:font-normal">
              <th>{view === "live" ? "Address" : "Preview"}</th>
              {!scope && <th className="hidden md:table-cell">Machine</th>}
              {view === "live" && <th className="hidden lg:table-cell">Forwards to</th>}
              <th className="hidden sm:table-cell">{view === "live" ? "Ends" : "Ended"}</th>
              {view === "live" && <th className="hidden md:table-cell">Status</th>}
              <th className="w-12" aria-label="Actions" />
            </tr>
          </thead>
          <tbody className="divide-y divide-divider border-b border-divider">
            {query.isPending ? (
              <TableRowsSkeleton
                rows={
                  lastRows ??
                  Math.min((view === "live" ? live : over) ?? 12, cursorPageSize)
                }
                columns={[
                  { bar: "w-56", second: "w-48 sm:hidden" },
                  !scope && { className: "hidden md:table-cell", bar: "w-20" },
                  view === "live" && { className: "hidden lg:table-cell", bar: "w-32" },
                  { className: "hidden sm:table-cell", bar: "w-20" },
                  view === "live" && { className: "hidden md:table-cell", bar: "w-16" },
                  { empty: true },
                ]}
              />
            ) : (
              shown.map((preview) => (
                <Row
                  key={preview.id}
                  preview={preview}
                  now={now}
                  machineName={scope ? undefined : (aliasOf(preview.owner_machine_id) ?? "")}
                />
              ))
            )}
          </tbody>
        </table>
        {query.data && (
          <ListPager page={query.data.page} size={cursorPageSize} total={query.data.total} go={pages.go} />
        )}
        {query.isError && <LoadError what="previews" error={query.error} retry={() => query.refetch()} />}
        {(query.isSuccess ? shown.length === 0 : query.isPending && lastRows === 0) && (
          <p className="py-12 text-center text-sm text-muted-foreground">
            {q ? `No previews match “${q}”` : view === "live" ? "No live previews" : "No ended previews"}
          </p>
        )}
      </div>
    </section>
  )
  return remembered ? (
    <RememberedEmpty name="previews-empty" empty={empty}>
      {list}
    </RememberedEmpty>
  ) : (
    list
  )
}

/** Confirms and stops a preview, from its row or its page. */
export function StopPreview({
  preview,
  open,
  onOpenChange,
}: {
  preview: Preview
  open: boolean
  onOpenChange: (open: boolean) => void
}) {
  const queryClient = useQueryClient()
  const workspace = useWorkspace()
  return (
    <ConfirmAction
      open={open}
      onOpenChange={onOpenChange}
      title="Stop this preview?"
      description={`${hostOf(preview.endpoint)} stops working right away. The app on the machine keeps running.`}
      action="Stop preview"
      pending="Stopping…"
      mutation={{
        mutationFn: () => stopPreview(preview.id),
        onSuccess: async () => {
          await Promise.all([
            queryClient.invalidateQueries({ queryKey: tunnelKeys.previews(workspace?.id ?? "") }),
            queryClient.invalidateQueries({ queryKey: previewQuery(preview.id).queryKey }),
          ])
          toast.success("Preview stopped")
        },
      }}
    />
  )
}

function Row({ preview, now, machineName }: { preview: Preview; now: number; machineName?: React.ReactNode }) {
  const [stopping, setStopping] = useShellState(`tunnels/preview-list.tsx:stopping:${preview.id}`, false)
  const [keeping, setKeeping] = useShellState(`tunnels/preview-list.tsx:keeping:${preview.id}`, false)
  const live = !ended(preview, now)
  const host = hostOf(preview.endpoint)

  const details: Entry = {
    kind: "item",
    label: "Details",
    icon: InfoIcon,
    href: `/previews/${encodeURIComponent(preview.id)}`,
  }
  const entries: Entry[] = live
    ? [
        details,
        {
          kind: "item",
          label: "Copy address",
          icon: CopyIcon,
          onSelect: () => void copyWithToast(preview.endpoint, "Address"),
        },
        {
          kind: "item",
          label: "See requests",
          icon: MagnifyingGlassIcon,
          href: `/previews/${encodeURIComponent(preview.id)}/inspect`,
        },
        ...(canMakePermanent(preview)
          ? ([
              { kind: "separator" },
              { kind: "item", label: "Make permanent…", icon: PushPinIcon, onSelect: () => setKeeping(true) },
            ] satisfies Entry[])
          : []),
        { kind: "separator" },
        { kind: "item", label: "Stop preview", icon: StopIcon, destructive: true, onSelect: () => setStopping(true) },
      ]
    : [details]

  const row = (actions: React.ReactNode) => (
    <tr
      className={`group relative [&>td]:h-14 [&>td]:px-3 ${live ? "transition-colors hover:bg-surface data-popup-open:bg-surface" : ""}`}
    >
      <td>
        <div className="flex min-w-0 items-center gap-2">
          {live ? (
            <a
              href={preview.endpoint}
              target="_blank"
              rel="noopener"
              className="truncate-x font-mono text-code font-medium trim-cap after:absolute after:inset-0"
            >
              {host}
            </a>
          ) : (
            // The server sends no address for a lease that ended: what it forwarded to names it.
            <span className="truncate-x font-mono text-code text-muted-foreground trim-cap">
              {host || originLabel(preview.target)}
            </span>
          )}
          {preview.access_mode === "private" && (
            <Badge variant="outline" className="font-normal text-muted-foreground trim-cap">
              Private
            </Badge>
          )}
        </div>
        {/* What the hidden columns say, on a phone. */}
        <div className="mt-1 flex items-center gap-1.5 truncate text-xs text-muted-foreground sm:hidden">
          {live ? <PreviewStatus preview={preview} /> : formatRelative(endedAt(preview), now)}
          {live && <span>· {endsLabel(preview, now)}</span>}
        </div>
      </td>
      {machineName !== undefined && <td className="hidden truncate md:table-cell">{machineName}</td>}
      {live && (
        <td className="hidden truncate font-mono text-code text-muted-foreground lg:table-cell">
          {originLabel(preview.target)}
        </td>
      )}
      <td className="hidden whitespace-nowrap text-muted-foreground sm:table-cell">
        {live ? endsLabel(preview, now) : formatRelative(endedAt(preview), now)}
      </td>
      {live && (
        <td className="hidden whitespace-nowrap text-muted-foreground md:table-cell">
          <PreviewStatus preview={preview} />
        </td>
      )}
      <td className="text-right">{actions}</td>
    </tr>
  )

  if (!entries.length) return row(null)
  return (
    <RowMenus
      label={`Actions for ${host}`}
      entries={entries}
      row={row}
      dialogs={
        <>
          <StopPreview preview={preview} open={stopping} onOpenChange={setStopping} />
          {keeping && <MakePermanentDialog preview={preview} onClose={() => setKeeping(false)} />}
        </>
      }
    />
  )
}
