"use client"

import { allItems } from "@/lib/all-items"
import { WarningIcon, WarningOctagonIcon } from "@phosphor-icons/react"
import { useQuery, useQueryClient } from "@tanstack/react-query"
import { ErrorBlock } from "@/components/error-block"
import { PanelSection } from "@/components/panel-section"
import { api, checkOperatorOnRefusal, pollInterval, useCan, type ApiError, type Schemas } from "@/lib/api"
import { formatBytes, formatCount } from "@/lib/format"

type Capacity = Schemas["OperatorCapacityPage"]
type Warning = Capacity["items"][number]["warnings"][number]

/** A value past its warning is coloured and marked, so its warning needs no sentence of its own. */
const levels = {
  critical: { Icon: WarningOctagonIcon, name: "Critical", tone: "text-destructive" },
  warning: { Icon: WarningIcon, name: "Warning", tone: "text-amber-600 dark:text-amber-400" },
} as const

/** Every page of the capacity report; the thresholds and the fleet's summary are the same on each. */
function useCapacity(enabled: boolean) {
  const client = useQueryClient()
  const path = "/v1/admin/infrastructure/capacity"
  return useQuery<Capacity, ApiError>({
    queryKey: ["capacity"],
    enabled,
    refetchInterval: pollInterval(30_000),
    queryFn: async ({ signal }) => {
      try {
        let first: Capacity | undefined
        const items = await allItems<Capacity["items"][number]>(async (at) => {
          const page = await api<Capacity>(`${path}?${new URLSearchParams(at)}`, signal)
          first ??= page
          return page
        })
        return { ...first!, items }
      } catch (error) {
        checkOperatorOnRefusal(client, path, error)
        throw error
      }
    },
  })
}

/** What each job of this node uses now, against the values it is warned at. */
export function NodeLoad({ nodes }: { nodes: { id: string; roles: string[] }[] }) {
  const allowed = useCan("operate")
  const report = useCapacity(allowed)
  if (!allowed) return null
  if (report.isError && !report.data)
    return <ErrorBlock what="the load" error={report.error} retry={() => report.refetch()} />
  if (!report.data) return null
  const { thresholds, items } = report.data
  // Tunnels first, as under Runs.
  const ordered = [...nodes].sort((a, b) => Number(a.roles.includes("relay")) - Number(b.roles.includes("relay")))
  return ordered.map((node) => {
    const load = items.find((item) => item.id === node.id)
    if (!load) return null
    const relay = node.roles.includes("relay")
    // [label, value, the value it is warned at, the server's warnings about it]
    const rows: [string, string, string | false, string[]][] = []
    if (load.cpu_sustained_percent !== undefined)
      rows.push([
        "CPU",
        `${Math.round(load.cpu_sustained_percent)}%`,
        !relay && `warning at ${thresholds.edge_cpu_warn_percent}%`,
        ["edge_cpu_high"],
      ])
    if (load.rss_bytes !== undefined)
      rows.push([
        "Memory",
        formatBytes(load.rss_bytes),
        relay && `warning at ${formatBytes(thresholds.relay_rss_warn_bytes)}`,
        ["relay_memory_high"],
      ])
    if (load.connections !== undefined) rows.push(["Connections", formatCount(load.connections), false, []])
    if (load.bytes_today !== undefined) rows.push(["Traffic today", formatBytes(load.bytes_today), false, []])
    if (load.bytes_month !== undefined)
      rows.push([
        "Traffic this month",
        formatBytes(load.bytes_month),
        `warning at ${formatBytes(thresholds.monthly_traffic_bytes * thresholds.traffic_warn_fraction)} of ${formatBytes(thresholds.monthly_traffic_bytes)}`,
        ["traffic_allowance_high", "traffic_allowance_exceeded"],
      ])
    const about = (codes: string[]): Warning | undefined =>
      load.warnings.find((warning) => codes.includes(warning.code))
    const rest = load.warnings.filter((warning) => !rows.some((row) => row[3].includes(warning.code)))
    return (
      <PanelSection key={node.id} title={relay ? "Relay load" : "Tunnel load"}>
        <dl className="flex flex-col gap-2" data-load={node.id}>
          {rows.map(([label, value, limit, codes]) => {
            const warned = about(codes)
            const level = warned && levels[warned.severity === "critical" ? "critical" : "warning"]
            return (
              <div key={label} className="flex items-baseline justify-between gap-3">
                <dt className="shrink-0 text-muted-foreground">{label}</dt>
                <dd className="text-right tabular-nums">
                  {/* The icon is inline text, so the value keeps its label's baseline. */}
                  <span className={level?.tone}>
                    {level && (
                      <level.Icon
                        weight="fill"
                        className="mr-1.5 inline size-4 align-text-bottom"
                        role="img"
                        aria-label={level.name}
                      />
                    )}
                    {value}
                  </span>
                  {limit && <span className="block text-xs text-muted-foreground">{limit}</span>}
                </dd>
              </div>
            )
          })}
        </dl>
        {rest.map((warning) => (
          <p
            key={warning.code}
            className={warning.severity === "critical" ? "text-destructive" : "text-muted-foreground"}
          >
            {warning.message}
          </p>
        ))}
      </PanelSection>
    )
  })
}
