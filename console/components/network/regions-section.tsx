"use client"

import { HoverTip } from "@/components/hover-tip"
import { CaretRightIcon, GlobeHemisphereWestIcon, PlusIcon } from "@phosphor-icons/react"
import Link from "next/link"
import { edgesQuery, managesWorkspace, relaysQuery, useApiQuery, type Workspace } from "@/lib/api"
import { regionsQuery, regionState, regionStateLabel, scopeOf } from "@/lib/network"
import { useShellState } from "@/lib/use-shell-state"
import { useFeature } from "@/lib/features"
import { NewRegionDialog } from "@/components/network/region-dialogs"
import { StatusDot, WithDot } from "@/components/status-dot"
import { LoadError } from "@/components/load-error"
import { SectionHeading } from "@/components/section"
import { Button } from "@/components/button"
import { ListOrEmpty } from "@/components/list-or-empty"
import { Empty, EmptyContent, EmptyDescription, EmptyHeader, EmptyMedia, EmptyTitle } from "@/components/ui/empty"
import { Table } from "@/components/data-table"

const count = (servers: number) => (servers === 1 ? "1 node" : `${servers} nodes`)

/**
 * Your own regions, one row each; a row opens the region, where its servers are. Paperboat's regions
 * are not listed here.
 */
export function RegionsSection({ workspace }: { workspace: Workspace | undefined }) {
  const scope = scopeOf(workspace)
  const team = workspace?.kind === "team"
  const [creating, setCreating] = useShellState("network/regions-section.tsx:creating", false)
  const regions = useApiQuery({ ...regionsQuery(scope), enabled: Boolean(workspace) })
  const none = regions.isSuccess && regions.data.length === 0
  const manage = managesWorkspace(workspace)
  // A server with its own accounts has only the nodes someone added: with none of your own and none for everyone, say what that costs.
  const ownServer = useFeature("own_accounts")
  const edges = useApiQuery({ ...edgesQuery, enabled: ownServer && none })
  const relays = useApiQuery({ ...relaysQuery, enabled: ownServer && none })
  const noNode = edges.data?.length === 0 && relays.data?.length === 0
  const create = manage && (
    <Button size="lg" onClick={() => setCreating(true)}>
      <PlusIcon data-icon="inline-start" />
      Add region
    </Button>
  )

  const heading = (action?: React.ReactNode) => (
    <SectionHeading title={team ? `${workspace?.name ?? "Team"} regions` : "Your regions"} action={action} />
  )

  return (
    <section>
      <ListOrEmpty
        isEmpty={regions.data ? none : regions.isError ? false : undefined}
        empty={
          <div className="flex flex-col gap-3">
            {heading()}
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
                    ? "Make a region, then add your machines to it as nodes."
                    : "An owner or admin of the team can add one."}
                </EmptyDescription>
              </EmptyHeader>
              <EmptyContent>{create}</EmptyContent>
            </Empty>
          </div>
        }
      >
        <div className="flex flex-col gap-3">
          {heading(create)}
          {regions.isError ? (
            <LoadError what="your regions" error={regions.error} retry={() => regions.refetch()} />
          ) : (
            <Table
              lastLine
              items={regions.data}
              rowKey={(region) => region.id}
              rowProps={(region) => ({ "data-region": region.id })}
              placeholders={2}
              columns={[
                {
                  header: "Region",
                  bar: "w-28",
                  cell: (region) => (
                    <WithDot
                      capitals
                      dot={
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
                      }
                    >
                      <Link
                        href={`/network/regions/${encodeURIComponent(region.id)}`}
                        className="min-w-0 truncate font-medium outline-none after:absolute after:inset-0 focus-visible:after:ring-2 focus-visible:after:ring-ring/30"
                      >
                        {region.name}
                      </Link>
                    </WithDot>
                  ),
                },
                {
                  header: "ID",
                  className: "hidden w-[22%] lg:table-cell",
                  bar: "w-16",
                  cell: (region) => <span className="block truncate font-mono text-code">{region.id}</span>,
                },
                {
                  header: "Nodes",
                  className: "hidden w-[20%] sm:table-cell",
                  bar: "w-16",
                  cell: (region) => count(region.machines),
                },
                {
                  header: "Open",
                  head: null,
                  className: "w-10 text-right",
                  bar: "size-4",
                  cell: () => <CaretRightIcon className="ml-auto size-4" />,
                },
              ]}
            />
          )}
        </div>
      </ListOrEmpty>
      {creating && <NewRegionDialog workspace={workspace?.id ?? ""} scope={scope} onClose={() => setCreating(false)} />}
    </section>
  )
}
