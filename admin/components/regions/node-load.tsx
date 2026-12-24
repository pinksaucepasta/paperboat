"use client"

import { useQuery } from "@tanstack/react-query"
import { ErrorBlock } from "@/components/error-block"
import { PanelSection } from "@/components/panel-section"
import { api, useCan, type ApiError, type Schemas } from "@/lib/api"
import { formatBytes, formatCount } from "@/lib/format"

type Capacity = Schemas["OperatorCapacityPage"]

/** Every page of the capacity report; the thresholds and the fleet's summary are the same on each. */
function useCapacity(enabled: boolean) {
  return useQuery<Capacity, ApiError>({
    queryKey: ["capacity"],
    enabled,
    refetchInterval: 30_000,
    queryFn: async ({ signal }) => {
      const all = await api<Capacity>("/v1/admin/infrastructure/capacity?limit=100", signal)
      for (let after = all.next_after; after && all.items.length < 1000; ) {
        const page = await api<Capacity>(`/v1/admin/infrastructure/capacity?limit=100&after=${encodeURIComponent(after)}`, signal)
        all.items.push(...page.items)
        after = page.next_after
      }
      return all
    },
  })
}

/** What each job of this node uses now, against the values it is warned at. */
export function NodeLoad({ nodes }: { nodes: { id: string; roles: string[] }[] }) {
  const allowed = useCan("operate")
  const report = useCapacity(allowed)
  if (!allowed) return null
  if (report.isError && !report.data) return <ErrorBlock what="the load" error={report.error} retry={() => report.refetch()} />
  if (!report.data) return null
  const { thresholds, items, summary } = report.data
  return (
    <>
      {nodes.map((node) => {
        const load = items.find((item) => item.id === node.id)
        if (!load) return null
        const relay = node.roles.includes("relay")
        const rows = [
          load.cpu_sustained_percent !== undefined && ["Processor", `${Math.round(load.cpu_sustained_percent)}%`, !relay && `warning at ${thresholds.edge_cpu_warn_percent}%`],
          load.rss_bytes !== undefined && ["Memory", formatBytes(load.rss_bytes), relay && `warning at ${formatBytes(thresholds.relay_rss_warn_bytes)}`],
          load.connections !== undefined && ["Connections", formatCount(load.connections)],
          load.bytes_today !== undefined && ["Traffic today", formatBytes(load.bytes_today)],
          load.bytes_month !== undefined && [
            "Traffic this month",
            formatBytes(load.bytes_month),
            `warning at ${formatBytes(thresholds.monthly_traffic_bytes * thresholds.traffic_warn_fraction)} of ${formatBytes(thresholds.monthly_traffic_bytes)}`,
          ],
        ].filter((row) => row !== false)
        return (
          <PanelSection key={node.id} title={relay ? "Relay load" : "Tunnel load"}>
            <dl className="flex flex-col gap-2" data-load={node.id}>
              {rows.map(([label, value, limit]) => (
                <div key={label as string} className="flex items-baseline justify-between gap-4">
                  <dt className="text-muted-foreground">{label}</dt>
                  <dd className="text-right tabular-nums">
                    {value}
                    {limit && <span className="block text-xs text-muted-foreground">{limit}</span>}
                  </dd>
                </div>
              ))}
            </dl>
            {load.warnings.map((warning) => (
              <p key={warning.code} className={warning.severity === "critical" ? "text-destructive" : "text-muted-foreground"}>
                {warning.message}
              </p>
            ))}
          </PanelSection>
        )
      })}
      <div className="flex items-baseline justify-between gap-4">
        <p className="text-muted-foreground">Workspaces slowed down, on all nodes</p>
        <p className="tabular-nums">{formatCount(summary.throttled_workspaces)}</p>
      </div>
    </>
  )
}
