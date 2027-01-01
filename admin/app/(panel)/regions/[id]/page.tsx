"use client"

import { PlusIcon } from "@phosphor-icons/react"
import dynamic from "next/dynamic"
import { HoverTip } from "@/components/hover-tip"
import { useParams, useRouter } from "next/navigation"
import { useState } from "react"
import { Name, Table } from "@/components/data-table"
import { ErrorBlock } from "@/components/error-block"
import { NeedsAttention, Page, Panel, RecordHeader } from "@/components/page"
import { RegionTitle, regionActions, type Region } from "@/components/regions/dialogs"
import { NodeLoad } from "@/components/regions/node-load"
import { useSelfhost, useSelfhostServers } from "@/components/regions/selfhost"
import { RemoveDialog, serverActions } from "@/components/regions/server-actions"
import { ActionMenu, copyAction, type DialogControl } from "@/components/row-menu"
import { Button } from "@/components/button"
import { DangerButton } from "@/components/danger-button"
import { Sheet, SheetContent } from "@/components/sheet"
import { useCan } from "@/lib/api"
import { count, formatBytes, formatCount } from "@/lib/format"
import { orReload, useLoadWhenIdle } from "@/lib/load-later"
import { useAllPages } from "@/lib/paging"
import { serverState, updating, type ServerStatus } from "@/lib/selfhost"
import {
  highest,
  serversOf,
  stateNames,
  stateOf,
  sum,
  updateOf,
  type Node,
  type Server,
  type ServerState,
} from "@/lib/servers"
import { useNow } from "@/lib/use-now"

const loadAddServerDialog = () => import("@/components/selfhost/add-dialog").then((m) => m.AddServerDialog)
const AddServerDialog = dynamic(orReload(loadAddServerDialog))
const loadServerPanel = () => import("@/components/selfhost/server-panel").then((m) => m.ServerPanel)
const ServerPanel = dynamic(orReload(loadServerPanel))

export default function RegionPage() {
  useLoadWhenIdle(loadAddServerDialog)
  useLoadWhenIdle(loadServerPanel)
  const { id } = useParams<{ id: string }>()
  const router = useRouter()
  const admin = useCan("admin")
  const [adding, setAdding] = useState(false)
  const regions = useAllPages<Region>("/v1/admin/regions", 30_000)
  const nodes = useAllPages<Node>(`/v1/admin/nodes?region=${encodeURIComponent(id)}`, 10_000)
  const added = useSelfhostServers()
  const source = useSelfhost()
  const [open, setOpen] = useState("")
  const region = regions.data?.find((r) => r.id === id)
  const own = added.data?.filter((s) => s.region === id)
  const servers = nodes.data && own ? serversOf(nodes.data, own) : undefined
  // Nothing else serves tunnels or passes traffic on: what takes this away says so.
  const onlyRegion = regions.data?.every((r) => r.id === id || !r.enabled || r.servers === 0) ?? false
  const only = onlyRegion && servers?.length === 1
  const selected = servers?.find((s) => s.server?.server_id === open)
  const failed = [nodes, added].find((q) => q.isError && !q.data)
  return (
    <Page parent={{ href: "/regions", title: "Regions" }} title={region?.display_name}>
      {regions.isError && !regions.data ? (
        <ErrorBlock what="this region" error={regions.error} retry={() => regions.refetch()} />
      ) : regions.data && !region ? (
        <p className="py-12 text-center text-sm text-muted-foreground">This region doesn’t exist.</p>
      ) : (
        <>
          <RecordHeader
            title={region && <RegionTitle region={region} />}
            facts={
              region
                ? [
                    <>
                      Region ID <span className="font-mono">{region.id}</span>
                    </>,
                    count(region.servers, "node", "nodes"),
                    count(region.machines, "machine connected", "machines connected"),
                    `${formatBytes(region.bytes_month)} this month`,
                  ]
                : []
            }
          >
            {admin && (!region || region.enabled) && (
              <Button size="lg" disabled={!region} onClick={() => setAdding(true)}>
                <PlusIcon data-icon="inline-start" />
                Add node
              </Button>
            )}
            <ActionMenu
              label="More"
              actions={[
                copyAction("region ID", id),
                ...(admin && region ? regionActions(region, onlyRegion, () => router.replace("/regions")) : []),
              ]}
            />
          </RecordHeader>
          <NeedsAttention
            ready={region !== undefined}
            items={[
              region?.enabled === false && {
                key: "off",
                title: "Turned off",
                detail: "Nobody is sent here. Turn it on in the menu above.",
              },
              region?.enabled === true &&
                region.down > 0 && {
                  key: "down",
                  title: count(region.down, "node is not answering", "nodes are not answering"),
                  detail: region.down === region.servers ? "Nobody can use this region." : "The others carry on.",
                },
            ]}
          />
          <Panel title="Nodes">
            {failed ? (
              <ErrorBlock what="the nodes" error={failed.error!} retry={() => failed.refetch()} />
            ) : (
              <Table
                items={servers}
                placeholders={3}
                rowKey={(s) => s.key}
                empty="No nodes yet."
                actions={admin ? (s) => serverActions(s, only) : undefined}
                columns={[
                  {
                    header: "Node",
                    cell: (s) => {
                      const state = stateOf(s)
                      // A dot says running and turned off; any other state needs its word.
                      const word = state !== "running" && state !== "off" && (
                        <span
                          className={
                            state === "down"
                              ? "shrink-0 text-xs text-destructive trim-cap"
                              : "shrink-0 text-xs text-muted-foreground trim-cap"
                          }
                        >
                          {state === "busy" ? "Busy" : stateNames[state]}
                        </span>
                      )
                      const dot = {
                        label: stateNames[state],
                        ok: state === "running",
                        warn: state === "busy" || state === "emptying" || state === "adding",
                        bad: state === "down",
                      }
                      return (
                        <Name
                          title={s.name}
                          state={dot}
                          mark={word}
                          onOpen={s.server ? () => setOpen(s.server!.server_id) : undefined}
                        />
                      )
                    },
                  },
                  {
                    header: "Address",
                    className: "hidden w-40 2xl:table-cell",
                    cell: (s) => (s.name === s.host ? "" : s.host),
                  },
                  {
                    header: "Version",
                    className: "hidden w-44 lg:table-cell",
                    cell: (s) => {
                      const { version, note, bad, running } = updateOf(s)
                      // One word beside the version; which version, or what happened, is in its tooltip.
                      const word = running
                        ? "Updating"
                        : !bad
                          ? "Behind"
                          : note?.endsWith("undone")
                            ? "Update undone"
                            : note?.endsWith("failed")
                              ? "Update failed"
                              : "Too old"
                      return (
                        <span className="flex items-center gap-2">
                          <span className="tabular-nums">{version || "Unknown"}</span>
                          {note && (
                            <HoverTip
                              label={note}
                              content={<span className={bad ? "text-xs text-destructive" : "text-xs"}>{word}</span>}
                            />
                          )}
                        </span>
                      )
                    },
                  },
                  {
                    header: "Machines connected",
                    className: "hidden w-40 sm:table-cell",
                    cell: (s) => formatCount(sum(s.nodes, (n) => n.carriers)),
                  },
                  {
                    header: "Load",
                    className: "hidden w-20 md:table-cell",
                    cell: (s) => {
                      const load = highest(s.nodes, (n) => n.load_percent)
                      return load === undefined ? "None" : `${Math.round(load)}%`
                    },
                  },
                  {
                    header: "Relay traffic",
                    className: "hidden w-28 md:table-cell",
                    cell: (s) =>
                      formatBytes(
                        sum(
                          s.nodes.filter((n) => n.roles.includes("relay")),
                          (n) => n.bytes_month,
                        ),
                      ),
                  },
                  {
                    header: "Edge traffic",
                    className: "hidden w-28 md:table-cell",
                    cell: (s) =>
                      formatBytes(
                        sum(
                          s.nodes.filter((n) => n.roles.includes("edge")),
                          (n) => n.bytes_month,
                        ),
                      ),
                  },
                ]}
              />
            )}
          </Panel>
          {adding && region && (
            <AddServerDialog
              source={source}
              region={{ id, name: region.display_name, node_prefix: region.node_prefix }}
              servers={added.data ?? []}
              onClose={() => setAdding(false)}
            />
          )}
          <Sheet open={Boolean(selected)} onOpenChange={(next) => !next && setOpen("")}>
            <SheetContent className="gap-0 data-[side=right]:w-full data-[side=right]:sm:max-w-xl">
              {selected?.server && (
                <NodePanel key={selected.key} row={selected} only={only} servers={added.data ?? []} />
              )}
            </SheetContent>
          </Sheet>
        </>
      )}
    </Page>
  )
}

/** The console's status, in the table's words for what only the nodes know. */
function nodeStatus(state: ServerState, server: NonNullable<Server["server"]>, now: number): ServerStatus {
  if (state === "out" || state === "emptying" || state === "busy")
    return { ok: false, warn: state !== "out", label: stateNames[state] }
  const own = serverState(server, now)
  if (state !== "down" || updating(server)) return own
  // A part of it that does answer is named under the title.
  return {
    ok: false,
    bad: true,
    label: stateNames.down,
    detail: own.detail ?? (own.ok || own.bad ? undefined : own.label),
  }
}

/** A node's panel: the console's, with the drain state, the admin's actions and Remove that asks why. */
function NodePanel({
  row,
  only,
  servers,
}: {
  row: Server
  only: boolean
  servers: NonNullable<ReturnType<typeof useSelfhostServers>["data"]>
}) {
  const source = useSelfhost()
  const now = useNow()
  const [removing, setRemoving] = useState(false)
  const server = row.server!
  const state = stateOf(row)
  // Taken out, being emptied or full is the nodes' own state; everything else is said as in the console.
  const status = nodeStatus(state, server, now)
  const control: DialogControl = { open: removing, onOpenChange: setRemoving }
  return (
    <ServerPanel
      source={source}
      server={server}
      servers={servers}
      status={status}
      actions={source.manage && <ActionMenu label="More" actions={serverActions(row, only, true)} />}
      load={<NodeLoad nodes={row.nodes} />}
      remove={
        <>
          <div className="flex items-center justify-between gap-4">
            <p className="text-muted-foreground">Takes it out of this region now.</p>
            <DangerButton onClick={() => setRemoving(true)}>Remove node</DangerButton>
          </div>
          {removing && <RemoveDialog row={row} only={only} {...control} />}
        </>
      }
    />
  )
}
