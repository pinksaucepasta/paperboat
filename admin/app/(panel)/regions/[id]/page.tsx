"use client"

import { useParams, useRouter } from "next/navigation"
import { useState } from "react"
import { Name, Table } from "@/components/data-table"
import { ErrorBlock } from "@/components/error-block"
import { NeedsAttention, Page, Panel, RecordHeader } from "@/components/page"
import { AddServerDialog } from "@/components/regions/add-server"
import { regionActions, type Region } from "@/components/regions/dialogs"
import { serverActions } from "@/components/regions/server-actions"
import { ActionMenu, copyAction } from "@/components/row-menu"
import { Button } from "@/components/ui/button"
import { useApiQuery, useCan, type Data } from "@/lib/api"
import { count, formatBytes, formatCount } from "@/lib/format"
import { useAllPages } from "@/lib/paging"
import { highest, serversOf, stateNames, stateOf, sum, updateOf, type Node } from "@/lib/servers"

export default function RegionPage() {
  const { id } = useParams<{ id: string }>()
  const router = useRouter()
  const admin = useCan("admin")
  const [adding, setAdding] = useState(false)
  const regions = useAllPages<Region>("/v1/admin/regions", "items", 30_000)
  const nodes = useAllPages<Node>(`/v1/admin/nodes?region=${encodeURIComponent(id)}`, "items", 10_000)
  const installed = useApiQuery<Data<"/v1/admin/selfhost/installations">>(["installed", id], `/v1/admin/selfhost/installations?limit=200&region=${encodeURIComponent(id)}`, 10_000)
  const region = regions.data?.find((r) => r.id === id)
  const servers = nodes.data && installed.data ? serversOf(nodes.data, installed.data.installations) : undefined
  const failed = [nodes, installed].find((q) => q.isError && !q.data)
  return (
    <Page parent={{ href: "/regions", title: "Regions" }} title={region?.display_name}>
      {regions.isError && !regions.data ? (
        <ErrorBlock what="this region" error={regions.error} retry={() => regions.refetch()} />
      ) : regions.data && !region ? (
        <p className="py-12 text-center text-sm text-muted-foreground">This region doesn’t exist.</p>
      ) : (
        <>
          <RecordHeader title={region?.display_name} facts={region ? [count(region.servers, "server", "servers"), count(region.machines, "machine", "machines"), `${formatBytes(region.bytes_month)} this month`] : []}>
            {admin && region?.enabled && (
              <Button size="lg" onClick={() => setAdding(true)}>
                Add server
              </Button>
            )}
            {region && <ActionMenu label="More" actions={[copyAction("region ID", id), ...(admin ? regionActions(region, () => router.replace("/regions")) : [])]} />}
          </RecordHeader>
          <NeedsAttention
            items={[
              region?.enabled === false && { key: "off", title: "Turned off", detail: "Nobody is sent here. Turn it on in the menu above." },
              region?.enabled === true && region.down > 0 && { key: "down", title: count(region.down, "server is not answering", "servers are not answering"), detail: region.down === region.servers ? "Nobody can use this region." : "The others carry on." },
            ]}
          />
          <Panel title="Servers">
            {failed ? (
              <ErrorBlock what="the servers" error={failed.error!} retry={() => failed.refetch()} />
            ) : (
              <Table
                items={servers}
                placeholders={3}
                rowKey={(s) => s.host}
                empty="No servers yet."
                actions={admin ? serverActions : undefined}
                columns={[
                  {
                    header: "Server",
                    cell: (s) => {
                      const state = stateOf(s)
                      return <Name title={s.name} below={s.name === s.host ? undefined : s.host} wrong={state === "down" ? "down" : state === "out" || state === "emptying" ? "off" : undefined} />
                    },
                  },
                  {
                    header: "State",
                    className: "w-40",
                    cell: (s) => {
                      const state = stateOf(s)
                      return <span className={state === "down" ? "text-destructive" : "text-foreground"}>{stateNames[state]}</span>
                    },
                  },
                  {
                    header: "Version",
                    className: "hidden w-52 lg:table-cell",
                    cell: (s) => {
                      const { version, note, bad } = updateOf(s)
                      return (
                        <>
                          <div className="truncate tabular-nums">{version || "Unknown"}</div>
                          {note && <div className={bad ? "truncate text-xs text-destructive" : "truncate text-xs"}>{note}</div>}
                        </>
                      )
                    },
                  },
                  { header: "Machines", className: "hidden w-28 sm:table-cell", cell: (s) => formatCount(sum(s.nodes, (n) => n.carriers)) },
                  {
                    header: "Load",
                    className: "hidden w-24 md:table-cell",
                    cell: (s) => {
                      const load = highest(s.nodes, (n) => n.load_percent)
                      return load === undefined ? "None" : `${Math.round(load)}%`
                    },
                  },
                  { header: "Traffic this month", className: "hidden w-40 md:table-cell", cell: (s) => formatBytes(sum(s.nodes, (n) => n.bytes_month)) },
                ]}
              />
            )}
          </Panel>
          {adding && region && <AddServerDialog region={region} servers={servers ?? []} open onOpenChange={setAdding} />}
        </>
      )}
    </Page>
  )
}
