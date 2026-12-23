"use client"

import { PencilSimpleIcon, PlusIcon } from "@phosphor-icons/react"
import { useRouter } from "next/navigation"
import { useDeferredValue } from "react"
import { managesWorkspace, useApiQuery, useWorkspace } from "@/lib/api"
import { cursorPageSize } from "@/lib/cursor-pages"
import {
  groupNodes,
  installationsQuery,
  regionsQuery,
  regionState,
  regionStateLabel,
  regionWarns,
  scopeOf,
  updating,
  type Node,
  type Region,
} from "@/lib/network"
import { usePageParam } from "@/lib/use-page-param"
import { useShellState } from "@/lib/use-shell-state"
import { AddMachineToRegionDialog, type Role } from "@/components/network/add-machine-to-region-dialog"
import { MachineTable } from "@/components/network/machine-table"
import { RegionNameDialog, RemoveRegionAction } from "@/components/network/region-dialogs"
import { ListPager } from "@/components/list-pager"
import { ListToolbar } from "@/components/list-toolbar"
import { LoadError } from "@/components/load-error"
import { StatusDot } from "@/components/machine-status"
import { Crumb, CrumbLink, PageHeader } from "@/components/page-header"
import { DangerZone, SectionHeading } from "@/components/section"
import { Button } from "@/components/ui/button"
import { InPlaceOf } from "@/components/skeletons"
import { Skeleton } from "@/components/ui/skeleton"

type Dialog = { kind: "rename" } | { kind: "remove" } | { kind: "add"; role: Role }

const sections: { role: Role; title: string; capability: "relay" | "tunnel"; none: string }[] = [
  {
    role: "edge",
    title: "Edges",
    capability: "tunnel",
    none: "No edges yet. Add one to serve tunnels from this region.",
  },
  {
    role: "relay",
    title: "Relays",
    capability: "relay",
    none: "No relays yet. Add one to carry traffic that can’t connect directly.",
  },
]

/**
 * One of your own regions: its edges and relays (a machine running both is in both lists), a way to add each,
 * Rename and Remove. Machines come from the paged, searchable installations list and are kept to this region.
 */
export function RegionPage({ id }: { id?: string }) {
  const router = useRouter()
  const workspace = useWorkspace()
  const scope = scopeOf(workspace)
  const manage = managesWorkspace(workspace)
  const [search, setSearch] = useShellState("network/region-page.tsx:search", "")
  const q = useDeferredValue(search.trim())
  const pages = usePageParam(q)
  const [dialog, setDialog] = useShellState<Dialog | undefined>("network/region-page.tsx:dialog")
  const regions = useApiQuery({ ...regionsQuery(scope), enabled: Boolean(workspace) && id !== undefined })
  const installations = useApiQuery({
    ...installationsQuery(scope, q, pages.page, id),
    enabled: Boolean(workspace) && id !== undefined,
    // Live progress while a machine updates.
    refetchInterval: (query) => (query.state.data?.items.some(updating) ? 5000 : 10_000),
  })
  const nodes = groupNodes(installations.data?.items ?? [])
  // A machine still pairing can name a region the list does not have yet.
  const region: Region | undefined =
    regions.data?.find((item) => item.id === id) ??
    (id && nodes.length ? { id, name: id, machines: 0, ready: 0 } : undefined)
  const loading = regions.isPending || installations.isPending
  const state = region && regionState(region, nodes)
  const nodesWith = (capability: "relay" | "tunnel"): Node[] =>
    nodes.filter((node) => node.installations.some((installation) => installation.capability === capability))

  return (
    <>
      <PageHeader>
        <CrumbLink href="/network/regions">Regions</CrumbLink>
        {region ? <Crumb>{region.name}</Crumb> : <Skeleton className="my-0.5 h-4 w-24" />}
      </PageHeader>
      <main className="mx-auto flex w-full max-w-6xl flex-1 flex-col gap-10 px-4 py-6 md:px-8 md:py-8">
        {regions.isError && <LoadError what="this region" error={regions.error} retry={() => regions.refetch()} />}
        {regions.isSuccess && !region && (
          <p className="py-12 text-center text-sm text-muted-foreground">This region doesn’t exist.</p>
        )}
        {(region || loading) && (
          <div className="flex flex-wrap items-start gap-x-4 gap-y-3" data-region={id}>
            <div className="flex min-w-0 flex-1 basis-60 flex-col gap-1">
              <div className="flex min-w-0 items-center gap-1">
                <h1 className="min-w-0 font-heading text-2xl font-semibold tracking-tight wrap-anywhere">
                  {region ? region.name : <Skeleton className="my-1 h-6 w-40" />}
                </h1>
                {region && manage && (
                  <Button
                    variant="ghost"
                    size="icon-sm"
                    aria-label="Rename region"
                    className="text-muted-foreground hover:text-foreground"
                    onClick={() => setDialog({ kind: "rename" })}
                  >
                    <PencilSimpleIcon />
                  </Button>
                )}
              </div>
              <div className="flex items-center gap-2 text-sm text-muted-foreground">
                {state ? (
                  <>
                    <StatusDot online={state === "ready"} warn={regionWarns(state)} />
                    <span data-region-status>{regionStateLabel[state]}</span>
                    {region.name !== id && (
                      <>
                        <span aria-hidden>·</span>
                        <span className="font-mono text-xs">{id}</span>
                      </>
                    )}
                  </>
                ) : (
                  <Skeleton className="my-0.5 h-4 w-32" />
                )}
              </div>
            </div>
          </div>
        )}
        {(q || (installations.data?.total ?? 0) > cursorPageSize) && (
          <ListToolbar search={{ value: search, onChange: setSearch, placeholder: "Search machines" }} />
        )}
        {(region || loading) &&
          sections.map(({ role, title, capability, none }, index) => {
            const rows = nodesWith(capability)
            return (
              <section key={role} className="flex flex-col gap-3">
                <SectionHeading
                  title={title}
                  action={
                    region && manage && (
                      <Button variant="outline" size="lg" onClick={() => setDialog({ kind: "add", role })}>
                        <PlusIcon data-icon="inline-start" />
                        Add {role}
                      </Button>
                    )
                  }
                />
                {installations.isError && !installations.data ? (
                  // Said once, in the first list's place; the second keeps its own.
                  index === 0 ? (
                    <LoadError
                      what="your machines"
                      error={installations.error}
                      retry={() => installations.refetch()}
                      instead={<MachineTable nodes={[]} loading />}
                    />
                  ) : (
                    <InPlaceOf placeholder={<MachineTable nodes={[]} loading />}>{null}</InPlaceOf>
                  )
                ) : loading || rows.length > 0 ? (
                  <MachineTable nodes={rows} loading={loading} />
                ) : (
                  <p className="border-y border-divider py-3 text-sm text-muted-foreground">
                    {q ? `No ${title.toLowerCase()} match “${q}”.` : none}
                  </p>
                )}
              </section>
            )
          })}
        {installations.data && region && (
          <ListPager page={pages.page} size={cursorPageSize} total={installations.data.total} go={pages.go} />
        )}
        {(region || loading) && manage && (
          <DangerZone
            title="Remove region"
            description="Only a region with no machines that no workspace uses can be removed."
            action="Remove"
            onAction={() => region && setDialog({ kind: "remove" })}
          />
        )}
      </main>

      {region && dialog?.kind === "rename" && (
        <RegionNameDialog scope={scope} region={region} onClose={() => setDialog(undefined)} />
      )}
      {region && dialog?.kind === "add" && (
        <AddMachineToRegionDialog
          scope={scope}
          region={region}
          role={dialog.role}
          onClose={() => setDialog(undefined)}
        />
      )}
      {region && dialog?.kind === "remove" && (
        <RemoveRegionAction
          scope={scope}
          region={region}
          open
          onOpenChange={(open) => !open && setDialog(undefined)}
          onRemoved={() => router.replace("/network/regions")}
        />
      )}
    </>
  )
}
