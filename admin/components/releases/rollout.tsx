"use client"

import { BarChart } from "@/components/bar-chart"
import { Facts, Panel } from "@/components/page"
import { Time } from "@/components/time"
import { type Schemas } from "@/lib/api"
import { count, formatCount, formatPlatform } from "@/lib/format"
import { useTimeFormat } from "@/lib/use-time-format"

type Rollout = Schemas["OperatorFleetRollout"]

function stateOf(r: Rollout) {
  if (r.action === "pause") return "Paused"
  if (r.action === "quarantine") return "Stopped, may not be installed"
  if (r.action === "revoke") return "Withdrawn"
  return r.rollout_percentage >= 100 ? "Going to every machine" : `Going to ${r.rollout_percentage}% of machines`
}

/** The version that goes out now: how far it is. */
export function CurrentRelease({ rollout: r, latest }: { rollout?: Rollout; latest?: string }) {
  const time = useTimeFormat()
  const reachable = r ? r.updated + r.older : 0
  const share = (part: number, whole: number) => (whole > 0 ? Math.round((part / whole) * 100) : 0)
  const version = r?.version ?? latest
  return (
    <Panel title="Current release">
      <Facts
        rows={[
          ["Version", version ?? "None yet"],
          r && ["Out since", <Time key="t" iso={r.started_at} />],
          r && ["State", stateOf(r)],
          r && ["Systems", r.platforms.map(formatPlatform).join(", ")],
          r && [
            "Updated",
            `${share(r.updated, reachable)}%, ${formatCount(r.updated)} of ${count(reachable, "machine", "machines")}`,
          ],
          r && [
            "Did not work",
            r.failed + r.rolled_back === 0 ? "None" : count(r.failed + r.rolled_back, "machine", "machines"),
          ],
          r && r.offline_since_start > 0 && ["Not seen since", count(r.offline_since_start, "machine", "machines")],
        ]}
      />
      {r && r.series.length > 1 && (
        <div className="flex flex-col gap-3 pt-3">
          <p className="text-xs text-muted-foreground">Share of machines updated, per day</p>
          <BarChart
            title="Share of machines on this version or a newer one"
            className="h-32"
            bars={r.series.map((d) => ({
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
