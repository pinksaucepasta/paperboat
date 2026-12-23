"use client"

import { CaretRightIcon, GlobeHemisphereWestIcon, PlusIcon } from "@phosphor-icons/react"
import Link from "next/link"
import { managesWorkspace, useApiQuery, type Workspace } from "@/lib/api"
import { regionsQuery, regionState, regionStateLabel, regionWarns, scopeOf } from "@/lib/network"
import { useLastCount } from "@/lib/last-count"
import { useShellState } from "@/lib/use-shell-state"
import { RegionNameDialog } from "@/components/network/region-dialogs"
import { StatusDot } from "@/components/machine-status"
import { LoadError } from "@/components/load-error"
import { SectionHeading } from "@/components/section"
import { TableRowsSkeleton } from "@/components/skeletons"
import { Button } from "@/components/ui/button"
import { Empty, EmptyContent, EmptyDescription, EmptyHeader, EmptyMedia, EmptyTitle } from "@/components/ui/empty"

const count = (machines: number) => (machines === 1 ? "1 machine" : `${machines} machines`)

/**
 * Your own regions, one row each; a row opens the region, where its edges and relays are. Paperboat's regions
 * are not listed here.
 */
export function RegionsSection({ workspace }: { workspace: Workspace | undefined }) {
  const scope = scopeOf(workspace)
  const team = workspace?.kind === "team"
  const [creating, setCreating] = useShellState("network/regions-section.tsx:creating", false)
  const regions = useApiQuery({ ...regionsQuery(scope), enabled: Boolean(workspace) })
  const lastRows = useLastCount(`network/regions:${workspace?.id ?? ""}`, regions.data?.length)
  const none = regions.isSuccess && regions.data.length === 0
  const manage = managesWorkspace(workspace)
  const create = manage && (
    <Button size="lg" onClick={() => setCreating(true)}>
      <PlusIcon data-icon="inline-start" />
      New region
    </Button>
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
            <EmptyTitle>Run your own servers in a region you name</EmptyTitle>
            <EmptyDescription>
              {manage ? "Create a region, then add a relay or an edge to it." : "An owner or admin of the team can create one."}
            </EmptyDescription>
          </EmptyHeader>
          <EmptyContent>{create}</EmptyContent>
        </Empty>
      )}
      {!regions.isError && !none && (
        <table className="w-full table-fixed text-sm">
          <colgroup>
            <col />
            <col className="w-[40%] sm:w-[26%]" />
            <col className="hidden w-[20%] sm:table-column" />
            <col className="w-10" />
          </colgroup>
          <thead className="border-b border-divider text-left text-xs text-muted-foreground">
            <tr className="[&>th]:h-9 [&>th]:px-3 [&>th]:font-normal">
              <th>Region</th>
              <th>Status</th>
              <th className="hidden sm:table-cell">Machines</th>
              <th aria-label="Open" />
            </tr>
          </thead>
          <tbody className="divide-y divide-divider border-b border-divider">
            {regions.isPending ? (
              <TableRowsSkeleton
                rows={lastRows || 2}
                columns={[
                  { bar: "w-28", second: "w-16" },
                  { bar: "w-16", dot: true },
                  { className: "hidden sm:table-cell", bar: "w-16" },
                  { empty: true },
                ]}
              />
            ) : (
              regions.data.map((region) => (
                <tr
                  key={region.id}
                  data-region={region.id}
                  className="relative transition-colors hover:bg-surface [&>td]:h-14 [&>td]:px-3"
                >
                  <td>
                    <Link
                      href={`/network/regions/${encodeURIComponent(region.id)}`}
                      className="flex min-w-0 flex-col outline-none after:absolute after:inset-0 focus-visible:after:ring-2 focus-visible:after:ring-ring/30"
                    >
                      <span className="truncate font-medium">{region.name}</span>
                      {region.name !== region.id && (
                        <span className="truncate font-mono text-xs text-muted-foreground">{region.id}</span>
                      )}
                    </Link>
                  </td>
                  <td>
                    <span className="flex items-center gap-2 text-muted-foreground">
                      <StatusDot
                        online={regionState(region, []) === "ready"}
                        warn={regionWarns(regionState(region, []))}
                      />
                      <span data-region-status>{regionStateLabel[regionState(region, [])]}</span>
                    </span>
                  </td>
                  <td className="hidden text-muted-foreground sm:table-cell">{count(region.machines)}</td>
                  <td className="text-right text-muted-foreground">
                    <CaretRightIcon className="ml-auto size-4" />
                  </td>
                </tr>
              ))
            )}
          </tbody>
        </table>
      )}
      {creating && <RegionNameDialog scope={scope} onClose={() => setCreating(false)} />}
    </section>
  )
}
