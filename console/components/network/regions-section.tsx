"use client"

import { HoverTip } from "@/components/hover-tip"
import { CaretRightIcon, GlobeHemisphereWestIcon, PlusIcon } from "@phosphor-icons/react"
import Link from "next/link"
import { useState } from "react"
import { edgesQuery, managesWorkspace, relaysQuery, useApiQuery, type Workspace } from "@/lib/api"
import { regionsQuery, regionState, regionStateLabel, scopeOf, serversQuery, type Region } from "@/lib/network"
import { useLastCount } from "@/lib/last-count"
import { useShellState } from "@/lib/use-shell-state"
import { useFeature } from "@/lib/features"
import { AddServerDialog } from "@/components/selfhost/add-dialog"
import { AddNode } from "@/components/network/node-sharing"
import { NewRegionDialog } from "@/components/network/region-dialogs"
import { useSelfhost } from "@/components/network/selfhost"
import { StatusDot } from "@/components/status-dot"
import { LoadError } from "@/components/load-error"
import { SectionHeading } from "@/components/section"
import { TableRowsSkeleton } from "@/components/skeletons"
import { Button } from "@/components/button"
import { Empty, EmptyContent, EmptyDescription, EmptyHeader, EmptyMedia, EmptyTitle } from "@/components/ui/empty"
import { ListHead, ListRow, ListTable } from "@/components/list-table"

const count = (servers: number) => (servers === 1 ? "1 node" : `${servers} nodes`)

/**
 * Your own regions, one row each; a row opens the region, where its servers are. Paperboat's regions
 * are not listed here.
 */
export function RegionsSection({ workspace }: { workspace: Workspace | undefined }) {
  const scope = scopeOf(workspace)
  const team = workspace?.kind === "team"
  const source = useSelfhost(workspace)
  const [creating, setCreating] = useShellState("network/regions-section.tsx:creating", false)
  const regions = useApiQuery({ ...regionsQuery(scope), enabled: Boolean(workspace) })
  const lastRows = useLastCount(`network/regions:${workspace?.id ?? ""}`, regions.data?.length)
  const none = regions.isSuccess && regions.data.length === 0
  const manage = managesWorkspace(workspace)
  // A server with its own accounts has only the nodes someone added: with none of your own and none for everyone, say what that costs.
  const ownServer = useFeature("own_accounts")
  const edges = useApiQuery({ ...edgesQuery, enabled: ownServer && none })
  const relays = useApiQuery({ ...relaysQuery, enabled: ownServer && none })
  const noNode = edges.data?.length === 0 && relays.data?.length === 0
  const [adding, setAdding] = useShellState("network/regions-section.tsx:adding", false)
  const [machine, setMachine] = useState<Region>()
  const servers = useApiQuery({ ...serversQuery(scope), enabled: Boolean(workspace) && machine !== undefined })
  const create = manage && (
    <div className="flex gap-2">
      <Button size="lg" variant="outline" onClick={() => setCreating(true)}>
        New region
      </Button>
      <Button size="lg" onClick={() => setAdding(true)}>
        <PlusIcon data-icon="inline-start" />
        Add node
      </Button>
    </div>
  )

  return (
    <section className="flex flex-col gap-3">
      <SectionHeading title={team ? `${workspace?.name ?? "Team"} regions` : "Your regions"} action={!none && create} />
      {regions.isError && <LoadError what="your regions" error={regions.error} retry={() => regions.refetch()} />}
      {none && (
        <Empty className="py-16">
          <EmptyHeader>
            <EmptyMedia variant="icon">
              <GlobeHemisphereWestIcon />
            </EmptyMedia>
            <EmptyTitle>Run your own nodes in a region you name</EmptyTitle>
            <EmptyDescription>
              {noNode &&
                "Until a node is added, tunnels and terminals in the browser do not work and some computers cannot connect. "}
              {manage
                ? "Add a node: a new machine, or the code of one that exists."
                : "An owner or admin of the team can add one."}
            </EmptyDescription>
          </EmptyHeader>
          <EmptyContent>{create}</EmptyContent>
        </Empty>
      )}
      {!regions.isError && !none && (
        <ListTable>
          <colgroup>
            <col />
            <col className="hidden w-[22%] lg:table-column" />
            <col className="w-[40%] sm:w-[26%]" />
            <col className="hidden w-[20%] sm:table-column" />
            <col className="w-10" />
          </colgroup>
          <ListHead>
            <th>Region</th>
            <th className="hidden lg:table-cell">ID</th>
            <th className="hidden sm:table-cell">Nodes</th>
            <th aria-label="Open" />
          </ListHead>
          <tbody className="divide-y divide-divider border-b border-divider">
            {regions.isPending ? (
              <TableRowsSkeleton
                rows={lastRows || 2}
                columns={[
                  { bar: "w-28" },
                  { className: "hidden lg:table-cell", bar: "w-16" },
                  { className: "hidden sm:table-cell", bar: "w-16" },
                  { className: "text-right", bar: "size-4" },
                ]}
              />
            ) : (
              regions.data.map((region) => (
                <ListRow key={region.id} data-region={region.id}>
                  <td>
                    <span className="flex min-w-0 items-center gap-2">
                      <Link
                        href={`/network/regions/${encodeURIComponent(region.id)}`}
                        className="min-w-0 truncate font-medium outline-none after:absolute after:inset-0 focus-visible:after:ring-2 focus-visible:after:ring-ring/30"
                      >
                        {region.name}
                      </Link>
                      <span data-region-status={regionStateLabel[regionState(region)]}>
                        <HoverTip
                          label={regionStateLabel[regionState(region)]}
                          content={
                            <StatusDot
                              online={regionState(region) === "ready"}
                              warn={regionState(region) === "degraded"}
                            />
                          }
                        />
                      </span>
                    </span>
                  </td>
                  <td className="hidden truncate font-mono text-code text-muted-foreground lg:table-cell">
                    {region.id}
                  </td>
                  <td className="hidden text-muted-foreground sm:table-cell">{count(region.machines)}</td>
                  <td className="text-right text-muted-foreground">
                    <CaretRightIcon className="ml-auto size-4" />
                  </td>
                </ListRow>
              ))
            )}
          </tbody>
        </ListTable>
      )}
      {creating && <NewRegionDialog workspace={workspace?.id ?? ""} scope={scope} onClose={() => setCreating(false)} />}
      {adding && regions.data && (
        <AddNode
          scope={scope}
          regions={regions.data}
          onMachine={(region) => {
            setAdding(false)
            setMachine(region)
          }}
          onRegion={() => {
            setAdding(false)
            setCreating(true)
          }}
          close={() => setAdding(false)}
        />
      )}
      {machine && servers.data && (
        <AddServerDialog
          source={source}
          region={machine}
          servers={servers.data}
          onClose={() => setMachine(undefined)}
        />
      )}
    </section>
  )
}
