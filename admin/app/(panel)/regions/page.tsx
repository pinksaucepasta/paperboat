"use client"

import { PlusIcon } from "@phosphor-icons/react"
import { useRouter } from "next/navigation"
import { useState } from "react"
import { Name, Table } from "@/components/data-table"
import { ErrorBlock } from "@/components/error-block"
import { regionHref } from "@/components/links"
import { Page, Panel } from "@/components/page"
import { AddRegionDialog, type Region } from "@/components/regions/dialogs"
import { Button } from "@/components/button"
import { useCan } from "@/lib/api"
import { formatBytes, formatCount } from "@/lib/format"
import { useAllPages } from "@/lib/paging"
import { regionState, regionStateLabel } from "@/lib/selfhost"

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
              <PlusIcon data-icon="inline-start" />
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
                cell: (r) => {
                  const state = regionState({ enabled: r.enabled, total: r.servers, ready: r.servers - r.down })
                  return (
                    <Name
                      href={regionHref(r.id)}
                      title={r.display_name}
                      state={
                        state === "off"
                          ? { label: "Turned off" }
                          : state === "no_nodes"
                            ? { label: regionStateLabel.no_nodes }
                            : state === "degraded" || state === "not_ready"
                              ? { label: `${r.down} not answering`, bad: true }
                              : { label: "Running", ok: true }
                      }
                    />
                  )
                },
              },
              {
                header: "Nodes",
                className: "hidden w-48 sm:table-cell xl:w-[22%]",
                cell: (r) =>
                  r.down > 0 && r.enabled ? (
                    <span className="text-destructive">
                      {r.servers}, {r.down} not answering
                    </span>
                  ) : (
                    r.servers
                  ),
              },
              {
                header: "Machines connected",
                className: "hidden w-44 sm:table-cell xl:w-[19%]",
                cell: (r) => formatCount(r.machines),
              },
              {
                header: "Traffic this month",
                className: "hidden w-40 md:table-cell xl:w-[18%]",
                cell: (r) => formatBytes(r.bytes_month),
              },
              {
                header: "Load",
                className: "hidden w-24 md:table-cell xl:w-[13%]",
                cell: (r) => (r.load_percent === undefined ? "None" : `${Math.round(r.load_percent)}%`),
              },
            ]}
          />
        )}
      </Panel>
      {adding && <AddRegionDialog open onOpenChange={setAdding} onDone={(id) => router.push(regionHref(id))} />}
    </Page>
  )
}
