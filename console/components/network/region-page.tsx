"use client"

import { useCount } from "@/lib/last-count"
import { HoverTip } from "@/components/hover-tip"
import { HardDrivesIcon, PencilSimpleIcon, PlusIcon } from "@phosphor-icons/react"
import { useRouter } from "next/navigation"
import { managesWorkspace, useApiQuery, useWorkspace } from "@/lib/api"
import { regionsQuery, regionState, regionStateLabel, scopeOf, serversQuery, type Region } from "@/lib/network"
import { serverState } from "@/lib/selfhost"
import { useNow } from "@/lib/use-now"
import { useShellState } from "@/lib/use-shell-state"
import { RemoveRegionAction, RenameRegionDialog } from "@/components/network/region-dialogs"
import { NodeShare, UseSharedNode } from "@/components/network/node-sharing"
import { RemovedServerDialog, RemoveServer, useSelfhost } from "@/components/network/selfhost"
import { ServerTable } from "@/components/network/server-table"
import { AddServerDialog } from "@/components/selfhost/add-dialog"
import { ServerPanel } from "@/components/selfhost/server-panel"
import { LoadError } from "@/components/load-error"
import { StatusDot } from "@/components/status-dot"
import { Crumb, CrumbLink, PageHeader } from "@/components/page-header"
import { DangerRow, DangerZone, SectionHeading } from "@/components/section"
import { Button } from "@/components/button"
import { Empty, EmptyContent, EmptyDescription, EmptyHeader, EmptyMedia, EmptyTitle } from "@/components/ui/empty"
import { Sheet, SheetContent } from "@/components/sheet"
import { PageMain, PageTitle } from "@/components/page-main"
import { KeptWidth } from "@/components/kept"
import { TextSkeleton } from "@/components/skeletons"
import { Skeleton } from "@/components/ui/skeleton"

/** One of your own regions: its servers, a way to add one, Rename and Remove. A row opens the server. */
export function RegionPage({ id }: { id?: string }) {
  const router = useRouter()
  const workspace = useWorkspace()
  const scope = scopeOf(workspace)
  const manage = managesWorkspace(workspace)
  const source = useSelfhost(workspace)
  const now = useNow()
  const [dialog, setDialog] = useShellState<"rename" | "remove" | "add" | "code" | undefined>(
    "network/region-page.tsx:dialog",
  )
  const [open, setOpen] = useShellState("network/region-page.tsx:server", "")
  const [removed, setRemoved] = useShellState("network/region-page.tsx:removed", "")
  const enabled = Boolean(workspace) && id !== undefined
  const regions = useApiQuery({ ...regionsQuery(scope), enabled })
  const all = useApiQuery({ ...serversQuery(scope), enabled })
  const servers = all.data?.filter((server) => server.region === id) ?? []
  const selected = servers.find((server) => server.server_id === open)
  // The two lists come one after the other: a server can name a region the first does not have yet.
  const region: Region | undefined =
    regions.data?.find((item) => item.id === id) ??
    (id && servers.length ? { id, name: id, node_prefix: id, machines: servers.length, ready: 0 } : undefined)
  const loading = regions.isPending || all.isPending
  const none = useCount("none", loading ? undefined : Number(servers.length === 0)) === 1
  const state = region && regionState(region)
  const add = manage && (
    <Button size="lg" onClick={() => setDialog("add")}>
      <PlusIcon data-icon="inline-start" />
      Add node
    </Button>
  )

  return (
    <>
      <PageHeader>
        <CrumbLink href="/network/regions">Regions</CrumbLink>
        {region ? <Crumb>{region.name}</Crumb> : <TextSkeleton className="w-24" />}
      </PageHeader>
      <PageMain className="flex flex-col gap-10">
        {regions.isError && <LoadError what="this region" error={regions.error} retry={() => regions.refetch()} />}
        {regions.isSuccess && !region && !all.isPending && (
          <p className="py-12 text-center text-sm text-muted-foreground">This region doesn’t exist.</p>
        )}
        {(region || loading) && (
          <div className="flex min-w-0 flex-col gap-1" data-region={id}>
            <div className="flex min-w-0 items-center gap-1">
              <PageTitle
                capitals
                dot={
                  loading && !region ? (
                    <Skeleton className="size-2 rounded-full" />
                  ) : (
                    state && (
                      <span data-region-status={regionStateLabel[state]}>
                        <HoverTip
                          label={regionStateLabel[state]}
                          content={<StatusDot online={state === "ready"} warn={state === "degraded"} />}
                        />
                      </span>
                    )
                  )
                }
              >
                {region ? (
                  <KeptWidth name="title">
                    <span title={region.name}>{region.name}</span>
                  </KeptWidth>
                ) : (
                  <span className="flex h-[1lh] items-center">
                    <KeptWidth name="title" className="h-[0.8em] w-40" />
                  </span>
                )}
              </PageTitle>
              {manage && (
                <Button
                  variant="ghost"
                  size="icon-lg"
                  aria-label="Rename region"
                  disabled={!region}
                  className="text-muted-foreground hover:text-foreground"
                  onClick={() => setDialog("rename")}
                >
                  <PencilSimpleIcon />
                </Button>
              )}
            </div>
            <div className="flex items-center gap-2 text-sm text-muted-foreground">
              {state ? (
                <span className="font-mono text-xs">{id}</span>
              ) : (
                <TextSkeleton line="text-xs" className="w-32" />
              )}
            </div>
          </div>
        )}
        {(region || loading) && (
          <section className="flex flex-col gap-3">
            <SectionHeading title="Nodes" action={!none && add} />
            {all.isError && !all.data ? (
              <LoadError
                what="your nodes"
                error={all.error}
                retry={() => all.refetch()}
                instead={<ServerTable servers={[]} loading />}
              />
            ) : !none ? (
              <ServerTable servers={servers} loading={loading} onOpen={(server) => setOpen(server.server_id)} />
            ) : (
              <Empty className="rounded-none border-y border-solid border-divider py-12">
                <EmptyHeader>
                  <EmptyMedia variant="icon">
                    <HardDrivesIcon />
                  </EmptyMedia>
                  <EmptyTitle>No nodes yet</EmptyTitle>
                  <EmptyDescription>
                    {manage
                      ? "Add a Linux machine with a public IP address as a node. You run one command on it and choose here what it does: serve your tunnels, relay your connections, or both."
                      : "An owner or admin of the team can add one."}
                  </EmptyDescription>
                </EmptyHeader>
                <EmptyContent>{add}</EmptyContent>
              </Empty>
            )}
          </section>
        )}
        {manage && (region || loading) && (
          <DangerZone>
            <DangerRow
              title="Remove region"
              description="Only a region with no nodes that no workspace uses can be removed."
              action="Remove"
              onAction={() => region && setDialog("remove")}
            />
          </DangerZone>
        )}
      </PageMain>

      <Sheet open={Boolean(selected)} onOpenChange={(next) => !next && setOpen("")}>
        <SheetContent className="gap-0 data-[side=right]:w-full data-[side=right]:sm:max-w-xl">
          {selected && (
            <ServerPanel
              key={selected.server_id}
              source={source}
              server={selected}
              servers={all.data ?? []}
              status={serverState(selected, now)}
              share={<NodeShare scope={scope} server={selected} />}
              remove={
                <RemoveServer
                  source={source}
                  scope={scope}
                  server={selected}
                  servers={all.data ?? []}
                  onRemoved={() => {
                    setOpen("")
                    setRemoved(selected.name)
                  }}
                />
              }
            />
          )}
        </SheetContent>
      </Sheet>
      {removed && <RemovedServerDialog name={removed} onClose={() => setRemoved("")} />}
      {region && dialog === "rename" && (
        <RenameRegionDialog scope={scope} region={region} onClose={() => setDialog(undefined)} />
      )}
      {region && workspace && all.data && dialog === "add" && (
        <AddServerDialog
          source={source}
          region={region}
          servers={all.data}
          onCode={() => setDialog("code")}
          onClose={() => setDialog(undefined)}
        />
      )}
      {region && all.data && dialog === "code" && (
        <UseSharedNode scope={scope} region={region} servers={all.data} close={() => setDialog(undefined)} />
      )}
      {region && dialog === "remove" && (
        <RemoveRegionAction
          scope={scope}
          region={region}
          open
          onOpenChange={(next) => !next && setDialog(undefined)}
          onRemoved={() => router.replace("/network/regions")}
        />
      )}
    </>
  )
}
