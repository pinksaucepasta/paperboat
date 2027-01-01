"use client"

import { BarChart } from "@/components/bar-chart"
import { Facts, FactSkeleton, Panel, type Fact } from "@/components/page"
import { Time } from "@/components/time"
import { type Schemas } from "@/lib/api"
import { count, formatCount, formatPlatform } from "@/lib/format"
import { useCount } from "@/lib/last-count"
import { KeptLines } from "@/components/kept"
import { useTimeFormat } from "@/lib/use-time-format"

type Rollout = Schemas["OperatorFleetRollout"]

/** The version that goes out now: how far it is. */
export function CurrentRelease({ rollout: r, latest, ready }: { rollout?: Rollout; latest?: string; ready: boolean }) {
  const time = useTimeFormat()
  const reachable = r ? r.updated + r.older : 0
  const share = (part: number, whole: number) => (whole > 0 ? Math.round((part / whole) * 100) : 0)
  const version = r?.version ?? latest
  // A first release has no rollout yet, and a new one no chart.
  const going = useCount("rollout", ready ? Number(Boolean(r)) : undefined, 1) > 0
  const chart = useCount("rollout-chart", ready ? Number(Boolean(r && r.series.length > 1)) : undefined, 1) > 0
  const away = useCount("rollout-away", ready ? Number(Boolean(r && r.offline_since_start > 0)) : undefined) > 0
  const value = (label: string, of: (rollout: Rollout) => React.ReactNode): Fact =>
    going && [
      label,
      <KeptLines key={label} name={label} className="w-32">
        {r && of(r)}
      </KeptLines>,
    ]
  return (
    <Panel title="Current release">
      <Facts
        rows={[
          ["Version", version ?? (ready ? "None yet" : <FactSkeleton key="v" />)],
          value("Out since", (r) => <Time iso={r.started_at} />),
          value("Systems", (r) => r.platforms.map(formatPlatform).join(", ")),
          value(
            "Updated",
            (r) =>
              `${share(r.updated, reachable)}%, ${formatCount(r.updated)} of ${count(reachable, "machine", "machines")}`,
          ),
          value("Did not work", (r) =>
            r.failed + r.rolled_back === 0 ? "None" : count(r.failed + r.rolled_back, "machine", "machines"),
          ),
          away && value("Not seen since", (r) => count(r.offline_since_start, "machine", "machines")),
        ]}
      />
      {chart && (
        <div className="flex flex-col gap-3 pt-3">
          <p className="text-xs text-muted-foreground">Share of machines updated, per day</p>
          <BarChart
            title="Share of machines on this version or a newer one"
            className="h-32"
            bars={(r?.series ?? []).map((d) => ({
              key: d.day,
              label: time.date(`${d.day}T12:00:00Z`, "day"),
              value: share(d.updated, d.total),
              text: `${share(d.updated, d.total)}% updated, ${formatCount(d.updated)} of ${formatCount(d.total)}`,
            }))}
          />
        </div>
      )}
    </Panel>
  )
}
