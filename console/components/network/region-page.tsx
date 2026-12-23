"use client"

import { HardDrivesIcon, PencilSimpleIcon, PlusIcon } from "@phosphor-icons/react"
import { useRouter } from "next/navigation"
import { useApiQuery, useWorkspace } from "@/lib/api"
import { regionsQuery, regionState, regionStateLabel, scopeOf, serversQuery, type Region } from "@/lib/network"
import { useShellState } from "@/lib/use-shell-state"
import { AddServerDialog } from "@/components/network/add-server-dialog"
import { RemoveRegionAction, RenameRegionDialog } from "@/components/network/region-dialogs"
import { ServerPanel } from "@/components/network/server-panel"
import { ServerTable } from "@/components/network/server-table"
import { LoadError } from "@/components/load-error"
import { StatusDot } from "@/components/machine-status"
import { Crumb, CrumbLink, PageHeader } from "@/components/page-header"
import { DangerZone, SectionHeading } from "@/components/section"
import { Button } from "@/components/ui/button"
import { Empty, EmptyContent, EmptyDescription, EmptyHeader, EmptyMedia, EmptyTitle } from "@/components/ui/empty"
import { Sheet, SheetContent } from "@/components/ui/sheet"
import { Skeleton } from "@/components/ui/skeleton"

/** One of your own regions: its servers, a way to add one, Rename and Remove. A row opens the server. */
export function RegionPage({ id }: { id?: string }) {
  const router = useRouter()
  const workspace = useWorkspace()
  const scope = scopeOf(workspace)
  const [dialog, setDialog] = useShellState<"rename" | "remove" | "add" | undefined>("network/region-page.tsx:dialog")
  const [open, setOpen] = useShellState("network/region-page.tsx:server", "")
  const enabled = Boolean(workspace) && id !== undefined
  const regions = useApiQuery({ ...regionsQuery(scope), enabled })
  const all = useApiQuery({ ...serversQuery(scope), enabled })
  const servers = all.data?.filter((server) => server.region === id) ?? []
  const selected = servers.find((server) => server.server_id === open)
  // The two lists come one after the other: a server can name a region the first does not have yet.
  const region: Region | undefined =
    regions.data?.find((item) => item.id === id) ??
    (id && servers.length ? { id, name: id, machines: servers.length, ready: 0 } : undefined)
  const loading = regions.isPending || all.isPending
  const state = region && regionState(region)
  const add = (
    <Button size="lg" onClick={() => setDialog("add")}>
      <PlusIcon data-icon="inline-start" />
      Add server
    </Button>
  )

  return (
    <>
      <PageHeader>
        <CrumbLink href="/network/regions">Regions</CrumbLink>
        {region ? <Crumb>{region.name}</Crumb> : <Skeleton className="my-0.5 h-4 w-24" />}
      </PageHeader>
      <main className="mx-auto flex w-full max-w-6xl flex-1 flex-col gap-10 px-4 py-6 md:px-8 md:py-8">
        {regions.isError && <LoadError what="this region" error={regions.error} retry={() => regions.refetch()} />}
        {regions.isSuccess && !region && !all.isPending && (
          <p className="py-12 text-center text-sm text-muted-foreground">This region doesn’t exist.</p>
        )}
        {(region || loading) && (
          <div className="flex min-w-0 flex-col gap-1" data-region={id}>
            <div className="flex min-w-0 items-center gap-1">
              <h1 className="min-w-0 font-heading text-2xl font-semibold tracking-tight wrap-anywhere">
                {region ? region.name : <Skeleton className="my-1 h-6 w-40" />}
              </h1>
              {region && (
                <Button
                  variant="ghost"
                  size="icon-sm"
                  aria-label="Rename region"
                  className="text-muted-foreground hover:text-foreground"
                  onClick={() => setDialog("rename")}
                >
                  <PencilSimpleIcon />
                </Button>
              )}
            </div>
            <div className="flex items-center gap-2 text-sm text-muted-foreground">
              {state ? (
                <>
                  <StatusDot online={state === "ready"} warn={state === "degraded"} />
                  <span data-region-status>{regionStateLabel[state]}</span>
                  <span aria-hidden>·</span>
                  <span className="font-mono text-xs">{id}</span>
                </>
              ) : (
                <Skeleton className="my-0.5 h-4 w-32" />
              )}
            </div>
          </div>
        )}
        {(region || loading) && (
          <section className="flex flex-col gap-3">
            <SectionHeading title="Servers" action={servers.length > 0 && add} />
            {all.isError && !all.data ? (
              <LoadError
                what="your servers"
                error={all.error}
                retry={() => all.refetch()}
                instead={<ServerTable servers={[]} loading />}
              />
            ) : loading || servers.length > 0 ? (
              <ServerTable servers={servers} loading={loading} onOpen={(server) => setOpen(server.server_id)} />
            ) : (
              <Empty className="rounded-none border-y border-solid border-divider py-12">
                <EmptyHeader>
                  <EmptyMedia variant="icon">
                    <HardDrivesIcon />
                  </EmptyMedia>
                  <EmptyTitle>No servers yet</EmptyTitle>
                  <EmptyDescription>
                    Add a Linux server with a public IP address. You run one line on it and choose here what it does: serve
                    your tunnels, relay your connections, or both.
                  </EmptyDescription>
                </EmptyHeader>
                <EmptyContent>{add}</EmptyContent>
              </Empty>
            )}
          </section>
        )}
        {(region || loading) && (
          <DangerZone
            title="Remove region"
            description="Only a region with no servers that no workspace uses can be removed."
            action="Remove"
            onAction={() => region && setDialog("remove")}
          />
        )}
      </main>

      <Sheet open={Boolean(selected)} onOpenChange={(next) => !next && setOpen("")}>
        <SheetContent className="gap-0 data-[side=right]:w-full data-[side=right]:sm:max-w-xl">
          {selected && (
            <ServerPanel
              key={selected.server_id}
              server={selected}
              servers={all.data ?? []}
              workspace={workspace}
              onRemoved={() => setOpen("")}
            />
          )}
        </SheetContent>
      </Sheet>
      {region && dialog === "rename" && (
        <RenameRegionDialog scope={scope} region={region} onClose={() => setDialog(undefined)} />
      )}
      {region && workspace && all.data && dialog === "add" && (
        <AddServerDialog workspace={workspace} region={region} servers={all.data} onClose={() => setDialog(undefined)} />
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
