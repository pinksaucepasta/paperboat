"use client"

import { Name, Table } from "@/components/data-table"
import { MachinesList } from "@/components/customers/machines"
import { ErrorBlock } from "@/components/error-block"
import { NotOnThisServer } from "@/components/not-on-this-server"
import { Page, Panel } from "@/components/page"
import { OldestAllowed } from "@/components/releases/oldest"
import { CurrentRelease } from "@/components/releases/rollout"
import { useApiQuery, useCan, useFeature, type Data, type Schemas } from "@/lib/api"
import { formatCount, formatPlatform } from "@/lib/format"
import { byVersion } from "@/lib/releases"

const systems = ["darwin", "linux", "windows"]

export default function ReleasesPage() {
  // A server someone runs themselves gets its releases from us: its updates are a tab of Settings.
  if (useFeature("releases")) return <Releases />
  return (
    <Page title="Releases">
      <NotOnThisServer href="/settings?tab=updates" home="Settings" />
    </Page>
  )
}

function Releases() {
  const admin = useCan("admin")
  const versions = useApiQuery<Data<"/v1/admin/fleet/versions">>(["fleet-versions"], "/v1/admin/fleet/versions", 60_000)
  const rollouts = useApiQuery<Data<"/v1/admin/fleet/rollouts">>(["fleet-rollouts"], "/v1/admin/fleet/rollouts", 60_000)
  const newest = useApiQuery<Schemas["AdminClientUpdatePolicy"]>(
    ["oldest", "pb"],
    admin ? "/v1/admin/client-update-policy" : null,
  )
  const current = rollouts.data?.rollouts[0]
  const total = versions.data?.machines ?? 0
  return (
    <Page title="Releases">
      {rollouts.isError && !rollouts.data ? (
        <ErrorBlock what="the current release" error={rollouts.error} retry={() => rollouts.refetch()} />
      ) : (
        <CurrentRelease
          rollout={current}
          latest={newest.data?.latest_version}
          ready={!rollouts.isPending && !newest.isLoading}
        />
      )}
      <Panel title="Who runs what">
        {versions.isError && !versions.data ? (
          <ErrorBlock what="the versions" error={versions.error} retry={() => versions.refetch()} />
        ) : (
          <Table
            items={versions.data && byVersion(versions.data.versions)}
            placeholders={5}
            rowKey={(r) => `${r.official}/${r.version}`}
            empty="No machine has said its version yet."
            columns={[
              {
                header: "Version",
                cell: (r) => (
                  <Name
                    href={r.version ? `/machines?version=${encodeURIComponent(r.version)}` : undefined}
                    title={r.version || "Unknown"}
                    mark={
                      <span className="truncate text-xs text-muted-foreground trim-cap">
                        {!r.official ? "Not ours" : r.version === current?.version ? "Current" : ""}
                      </span>
                    }
                  />
                ),
              },
              {
                header: "Share",
                track: true,
                className: "w-40 sm:w-56 xl:w-[26%]",
                cell: (r) => (
                  <span className="flex items-center gap-3">
                    <span className="h-1.5 min-w-0 flex-1 overflow-hidden rounded-full bg-surface">
                      <span
                        className="block h-full rounded-full bg-primary/70"
                        style={{ width: `${total > 0 ? (r.machines / total) * 100 : 0}%` }}
                      />
                    </span>
                    <span className="w-10 text-right tabular-nums">
                      {r.machines > 0 && r.machines * 200 < total
                        ? "<1"
                        : total > 0
                          ? Math.round((r.machines / total) * 100)
                          : 0}
                      %
                    </span>
                  </span>
                ),
              },
              ...systems.map((s) => ({
                header: formatPlatform(s),
                className: "hidden w-24 lg:table-cell xl:w-[11%]",
                cell: (r: ReturnType<typeof byVersion>[number]) => formatCount(r.by[s] ?? 0),
              })),
              {
                header: "Machines",
                className: "hidden w-28 md:table-cell xl:w-[13%]",
                cell: (r) => formatCount(r.machines),
              },
            ]}
          />
        )}
      </Panel>
      <Panel title="Updates that did not work">
        <MachinesList filters={{ update: "failed" }} empty="Every machine that tried to update did." />
      </Panel>
      {admin && <OldestAllowed />}
    </Page>
  )
}
