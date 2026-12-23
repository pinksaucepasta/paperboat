"use client"

import { useRouter } from "next/navigation"
import { useState } from "react"
import { Name, Table } from "@/components/data-table"
import { ErrorBlock } from "@/components/error-block"
import { regionHref } from "@/components/links"
import { Page, Panel } from "@/components/page"
import { Core } from "@/components/regions/core"
import { AddRegionDialog, type Region } from "@/components/regions/dialogs"
import { Button } from "@/components/ui/button"
import { useCan } from "@/lib/api"
import { count, formatBytes, formatCount } from "@/lib/format"
import { useAllPages } from "@/lib/paging"

export default function RegionsPage() {
  const router = useRouter()
  const admin = useCan("admin")
  const [adding, setAdding] = useState(false)
  const regions = useAllPages<Region>("/v1/admin/regions", "items", 30_000)
  return (
    <Page title="Regions">
      <Panel
        title="Regions"
        action={
          admin && (
            <Button size="lg" onClick={() => setAdding(true)}>
              Add region
            </Button>
          )
        }
      >
        {regions.isError && !regions.data ? (
          <ErrorBlock what="the regions" error={regions.error} retry={() => regions.refetch()} />
        ) : (
          <Table
            items={regions.data}
            placeholders={4}
            rowKey={(r) => r.id}
            empty="No regions yet."
            columns={[
              {
                header: "Region",
                cell: (r) => (
                  <Name
                    href={regionHref(r.id)}
                    title={r.display_name}
                    below={!r.enabled ? "Turned off" : r.down > 0 ? <span className="text-destructive">{count(r.down, "server is", "servers are")} not answering</span> : count(r.servers, "server", "servers")}
                    wrong={r.enabled ? (r.down > 0 ? "down" : undefined) : "off"}
                  />
                ),
              },
              { header: "Servers", className: "hidden w-28 sm:table-cell", cell: (r) => r.servers },
              { header: "Machines", className: "w-28", cell: (r) => formatCount(r.machines) },
              { header: "Traffic this month", className: "hidden w-40 md:table-cell", cell: (r) => formatBytes(r.bytes_month) },
              { header: "Load", className: "hidden w-24 md:table-cell", cell: (r) => (r.load_percent === undefined ? "None" : `${Math.round(r.load_percent)}%`) },
            ]}
          />
        )}
      </Panel>
      <Core />
      {adding && <AddRegionDialog open onOpenChange={setAdding} onDone={(id) => router.push(regionHref(id))} />}
    </Page>
  )
}
