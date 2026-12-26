"use client"

import { PlusIcon, DownloadSimpleIcon } from "@phosphor-icons/react"
import { useState } from "react"
import { Name, Table } from "@/components/data-table"
import { MachinesList } from "@/components/customers/machines"
import { ErrorBlock } from "@/components/error-block"
import { NeedsAttention, Page, Panel } from "@/components/page"
import { OldestAllowed } from "@/components/releases/oldest"
import { CurrentRelease, RollOutDialog, SignedFileDialog, targetName } from "@/components/releases/rollout"
import { CopyButton } from "@/components/copy-button"
import { Button } from "@/components/button"
import { useApiQuery, useCan, useFeature, type Data, type Schemas } from "@/lib/api"
import { formatCount, formatPlatform } from "@/lib/format"
import { byDecision, byVersion, requestFile, type Request, type SignedDecision } from "@/lib/releases"

const systems = ["darwin", "linux", "windows"]

const asked = (requests: Request[]) => {
  const [r] = requests
  const where = requests.length === 1 ? `on ${targetName(r)}` : `on ${requests.length} systems`
  if (r.action === "promote") return `Send ${r.version} to ${r.rollout_percentage}% ${where}`
  return `${r.action === "pause" ? "Pause" : r.action === "quarantine" ? "Stop" : "Withdraw"} ${r.version} ${where}`
}

function save(name: string, text: string) {
  const url = URL.createObjectURL(new Blob([text], { type: "application/json" }))
  const link = document.createElement("a")
  link.href = url
  link.download = name
  link.click()
  URL.revokeObjectURL(url)
}

export default function ReleasesPage() {
  // A server someone runs themselves gets its releases from us: its updates are a tab of Settings.
  return useFeature("releases") ? <Releases /> : null
}

function Releases() {
  const admin = useCan("admin")
  const [dialog, setDialog] = useState<"sign" | "roll-out">()
  const versions = useApiQuery<Data<"/v1/admin/fleet/versions">>(["fleet-versions"], "/v1/admin/fleet/versions", 60_000)
  const rollouts = useApiQuery<Data<"/v1/admin/fleet/rollouts">>(["fleet-rollouts"], "/v1/admin/fleet/rollouts", 60_000)
  const newest = useApiQuery<Schemas["AdminClientUpdatePolicy"]>(
    ["oldest", "pb"],
    admin ? "/v1/admin/client-update-policy" : null,
  )
  // Signing is optional: a server without it answers that it is not set up, and the page leaves it out.
  const requests = useApiQuery<{ requests: Request[] }>(
    ["signing", "requests"],
    admin ? "/v1/admin/release-authority/requests?limit=200" : null,
    60_000,
  )
  const bundles = useApiQuery<{ bundles: SignedDecision[] }>(
    ["signing", "bundles"],
    admin ? "/v1/admin/release-authority/bundles?limit=200" : null,
    60_000,
  )
  const signed = bundles.data?.bundles
  const current = rollouts.data?.rollouts[0]
  const total = versions.data?.machines ?? 0
  return (
    <Page title="Releases">
      <NeedsAttention
        items={byDecision((requests.data?.requests ?? []).filter((r) => r.status === "pending")).map((group) => ({
          key: group[0].id,
          title: `Waits for signatures: ${asked(group)}`,
          detail: `${group.length > 1 ? `${group.map(targetName).join("; ")}. ` : ""}Send the request to the signers, then add the file they return.`,
          action: (
            <span className="flex flex-wrap items-center gap-2">
              <CopyButton value={requestFile(group)} label="Copy the request" />
              <Button
                size="lg"
                variant="outline"
                onClick={() => save(`release-request-${group[0].version}-${group[0].action}.json`, requestFile(group))}
              >
                <DownloadSimpleIcon data-icon="inline-start" />
                Download request
              </Button>
              <Button size="lg" onClick={() => setDialog("sign")}>
                <PlusIcon data-icon="inline-start" />
                Add signed file
              </Button>
            </span>
          ),
        }))}
      />
      {rollouts.isError && !rollouts.data ? (
        <ErrorBlock what="the current release" error={rollouts.error} retry={() => rollouts.refetch()} />
      ) : (
        <CurrentRelease rollout={current} latest={newest.data?.latest_version} signed={signed} />
      )}
      <Panel
        title="Who runs what"
        action={
          signed && (
            <Button size="lg" variant="outline" onClick={() => setDialog("roll-out")}>
              Roll out a version
            </Button>
          )
        }
      >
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
      {dialog === "sign" && <SignedFileDialog open onOpenChange={() => setDialog(undefined)} />}
      {dialog === "roll-out" && signed && (
        <RollOutDialog
          latest={newest.data?.latest_version}
          signed={signed}
          open
          onOpenChange={() => setDialog(undefined)}
        />
      )}
    </Page>
  )
}
