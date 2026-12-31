"use client"

import { ArrowDownIcon, ArrowUpIcon } from "@phosphor-icons/react"
import { useQuery } from "@tanstack/react-query"
import { useState } from "react"
import { ActionDialog } from "@/components/action-dialog"
import { ErrorBlock } from "@/components/error-block"
import { Choice } from "@/components/choice"
import { optionsOf } from "@/components/fields"
import { KeptPart } from "@/components/kept"
import { OneLine } from "@/components/one-line"
import { Facts, Panel } from "@/components/page"
import type { DialogControl } from "@/components/row-menu"
import { HoverTip } from "@/components/hover-tip"
import { SettingRow } from "@/components/section"
import { StatusDot, WithDot } from "@/components/status-dot"
import { Switch } from "@/components/switch"
import { Time } from "@/components/time"
import { Button } from "@/components/button"
import { Checkbox } from "@/components/ui/checkbox"
import { Skeleton } from "@/components/ui/skeleton"
import { Label } from "@/components/label"
import { operatorAction, post, useApiQuery, useCan, type Data, type Schemas } from "@/lib/api"
import type { paths } from "@/lib/api-schema"
import { useAllPages } from "@/lib/paging"
import { behind, inOrder, stepStates } from "@/lib/updates"
import { useCount } from "@/lib/last-count"
import { useSave } from "@/lib/use-save"
import { KeptWidth } from "@/components/kept"
import { TextSkeleton } from "@/components/skeletons"

type Updates = Data<"/v1/admin/updates">
type Run = Schemas["UpdateRun"]
type Settings = Schemas["UpdateSettings"]
type Check = paths["/v1/admin/updates/check"]["post"]["responses"][200]["content"]["application/json"]["data"]

/** Updates of a server that runs its own releases from us: the version, one button for every machine, and how it went. */
export function UpdatesSettings() {
  const admin = useCan("operate")
  const updates = useApiQuery<Updates>(["updates"], "/v1/admin/updates", (data) =>
    data?.run?.state === "running" ? 3000 : 60_000,
  )
  const [open, setOpen] = useState(false)
  const data = updates.data
  const control = { open: true, onOpenChange: setOpen }
  const running = data?.run?.state === "running"
  // What of it there was last time.
  const newer = useCount("newer", data && Number(Boolean(data.available))) > 0
  const steps = useCount("steps", data && (data.run?.steps.length ?? 0))
  // What stands at the end of each: its state and its button, a bit each.
  const kinds = useCount(
    "kinds",
    data &&
      (data.run?.steps ?? []).reduce(
        (sum, step, n) =>
          sum + (Number(saysState(step)) + 2 * Number(admin && !running && behind(step, data.version))) * 4 ** n,
        0,
      ),
  )
  const nodes = useCount("behind", data && data.own_nodes_behind) > 0
  const again = useCount("again", data && Number(data.run?.can_continue ?? 0) + 2 * Number(data.run?.can_retry ?? 0))
  const value = (of: (data: Updates) => React.ReactNode) => (data ? of(data) : <TextSkeleton className="w-32" />)
  return (
    <>
      {updates.isError && !data ? (
        <ErrorBlock what="the updates" error={updates.error} retry={() => updates.refetch()} />
      ) : (
        <>
          <Panel
            title="Version"
            action={
              admin &&
              newer &&
              !running && (
                <Button size="lg" disabled={!data} onClick={() => setOpen(true)}>
                  {data?.available ? (
                    <KeptWidth name="update">Update to {data.available.version}</KeptWidth>
                  ) : (
                    <KeptWidth name="update" className="h-[0.8em] w-28 bg-current/20" />
                  )}
                </Button>
              )
            }
          >
            <Facts
              rows={[
                ["Running version", value((d) => <span className="font-mono text-code">{d.version}</span>)],
                [
                  "New version",
                  !data ? (
                    newer ? (
                      <NewVersion key="new" />
                    ) : (
                      <TextSkeleton className="w-48" />
                    )
                  ) : data.available ? (
                    <NewVersion key="new" available={data.available} />
                  ) : (
                    "None, you have the newest"
                  ),
                ],
                newer && ["Released", value((d) => d.available && <Time iso={d.available.published_at} relative />)],
                data?.channel === "next" && ["Channel", "next"],
                nodes && ["Nodes behind", value((d) => d.own_nodes_behind)],
              ]}
            />
          </Panel>
          {!data && steps > 0 && (
            <section className="flex min-w-0 flex-col gap-3">
              <div className="flex min-h-8 flex-wrap items-center gap-x-1.5 gap-y-3">
                {/* As high as a heading, which stands on its capitals. */}
                <div className="-my-[5.5px]">
                  <TextSkeleton className="w-48" />
                </div>
                {admin && again > 0 && (
                  <div className="ml-auto max-sm:w-full">
                    <span className={runActions}>
                      {again % 2 === 1 && (
                        <Button size="lg" variant="outline" disabled>
                          Continue with the others
                        </Button>
                      )}
                      {again > 1 && (
                        <Button size="lg" variant="outline" disabled>
                          Retry
                        </Button>
                      )}
                    </span>
                  </div>
                )}
              </div>
              <ul className="border-t border-divider">
                {Array.from({ length: steps }, (_, n) => (
                  <li key={n} className="flex min-h-12 items-center gap-3 border-b border-divider py-2">
                    <span className="flex flex-1">
                      <TextSkeleton className="w-32" />
                    </span>
                    <TextSkeleton className="hidden w-20 sm:flex" />
                    {Math.floor(kinds / 4 ** n) % 2 === 1 && <TextSkeleton className="w-12" />}
                    {Math.floor(kinds / 4 ** n) % 4 > 1 && (
                      <Button variant="outline" disabled>
                        Update
                      </Button>
                    )}
                  </li>
                ))}
              </ul>
            </section>
          )}
          {data?.run && <RunPanel run={data.run} version={data.version} admin={admin} />}
          <When settings={data?.settings} admin={admin} />
        </>
      )}
      {open && data?.available && <UpdateDialog {...control} version={data.available.version} />}
    </>
  )
}

const saysState = (step: Run["steps"][number]) => step.state !== "updated" && step.state !== "waiting"

const runActions = "grid w-full auto-cols-fr grid-flow-col gap-2 sm:flex sm:w-auto"

/** Without `available` while it loads. */
function NewVersion({ available }: { available?: NonNullable<Updates["available"]> }) {
  return (
    <span className="flex items-center gap-3 whitespace-nowrap">
      {available ? (
        <span className="min-w-0 truncate font-mono text-code">{available.version}</span>
      ) : (
        <TextSkeleton className="w-24" />
      )}
      {(!available || available.notes_url) && (
        <a
          href={available?.notes_url}
          target="_blank"
          rel="noopener noreferrer"
          className="ml-auto shrink-0 underline underline-offset-4"
        >
          What is new
        </a>
      )}
    </span>
  )
}

function RunPanel({ run, version, admin }: { run: Run; version: string; admin: boolean }) {
  const [asked, setAsked] = useState<{ title: string; path: string; pending: string }>()
  const running = run.state === "running"
  const title = {
    running: `Updating to ${run.version}`,
    failed: `The update to ${run.version} stopped`,
    done: `Updated to ${run.version}`,
    stopped: `Stopped at ${run.version}`,
  }[run.state]
  const runPath = `/v1/admin/updates/${encodeURIComponent(run.run_id)}`
  return (
    <Panel
      title={title}
      action={
        admin && (
          <span data-full className={runActions}>
            {run.can_continue && (
              <Button
                size="lg"
                variant="outline"
                onClick={() =>
                  setAsked({ title: "Continue with the others", path: `${runPath}/continue`, pending: "Continuing…" })
                }
              >
                Continue with the others
              </Button>
            )}
            {run.can_retry && (
              <Button
                size="lg"
                variant="outline"
                onClick={() => setAsked({ title: "Retry", path: `${runPath}/retry`, pending: "Retrying…" })}
              >
                Retry
              </Button>
            )}
          </span>
        )
      }
    >
      <ul className="border-t border-divider" data-update-steps>
        {run.steps.map((step, index) => (
          <li key={index} className="flex min-h-12 items-center gap-3 border-b border-divider py-2 text-sm">
            <span className="flex min-w-0 flex-1 items-center gap-2">
              <WithDot
                capitals
                dot={
                  <HoverTip
                    label={stepStates[step.state]}
                    content={
                      <StatusDot
                        online={step.state === "updated"}
                        warn={step.state === "running"}
                        bad={step.state === "failed"}
                      />
                    }
                  />
                }
              >
                <span className="max-w-full shrink-0 truncate font-medium">{step.name}</span>
              </WithDot>
              {step.message && <OneLine className="text-xs text-muted-foreground">{step.message}</OneLine>}
            </span>
            {step.version && (
              <span className="hidden font-mono text-xs text-muted-foreground sm:inline">{step.version}</span>
            )}
            {saysState(step) && <span className="shrink-0 text-muted-foreground">{stepStates[step.state]}</span>}
            {admin && !running && behind(step, version) && (
              <Button
                variant="outline"
                onClick={() =>
                  setAsked({
                    title: `Update ${step.name}`,
                    pending: "Updating…",
                    path: `/v1/admin/updates/regions/${encodeURIComponent(step.region!)}`,
                  })
                }
              >
                Update
              </Button>
            )}
          </li>
        ))}
      </ul>
      {asked && (
        <ActionDialog
          open
          onOpenChange={() => setAsked(undefined)}
          title={`${asked.title}?`}
          target="updates"
          submitLabel={asked.title}
          pendingLabel={asked.pending}
          run={(h) => operatorAction("POST", asked.path, h)}
        />
      )}
    </Panel>
  )
}

/** Asks the server whether the update can start before offering to start it. */
function UpdateDialog({ version, ...control }: { version: string } & DialogControl) {
  // gcTime 0: every opening looks again.
  const check = useQuery({
    queryKey: ["update-check"],
    queryFn: () => post<Check>("/v1/admin/updates/check"),
    gcTime: 0,
    staleTime: Infinity,
    retry: false,
  })
  const [stop, setStop] = useState(false)
  const result = check.data
  return (
    <ActionDialog
      {...control}
      title={`Update to ${version}?`}
      description="Every machine is updated, one after the other. Terminals keep running."
      target="updates"
      submitLabel={result?.short_stop ? "Update with a short stop" : "Update"}
      pendingLabel="Updating…"
      valid={result?.ready === true}
      run={(h) =>
        operatorAction("POST", "/v1/admin/updates", h, {
          version,
          ...(result?.short_stop && { short_stop: true }),
          ...(stop && { stop_after_server: true }),
        })
      }
    >
      {check.isError ? (
        <ErrorBlock what="the check" error={check.error} retry={() => check.refetch()} />
      ) : !result ? (
        <KeptPart name="check" first={104} />
      ) : (
        <KeptPart name="check">
          <ul className="flex flex-col gap-1.5 text-sm">
            {result.checks.map((each) => (
              <li key={each.name}>
                <WithDot
                  capitals
                  before
                  dot={<StatusDot online={each.ok} className={each.ok ? undefined : "bg-destructive"} />}
                >
                  <span className="min-w-0 wrap-anywhere">{each.message}</span>
                </WithDot>
              </li>
            ))}
          </ul>
        </KeptPart>
      )}
      <Label className="flex items-center gap-2 text-sm">
        <Checkbox checked={stop} onCheckedChange={(on) => setStop(on === true)} />
        Stop after the server, then update regions one by one
      </Label>
    </ActionDialog>
  )
}

const hours = Object.fromEntries(Array.from({ length: 24 }, (_, hour) => [`${hour}`, `${hour}:00 UTC`]))

type Region = Schemas["OperatorRegion"]

/** When updates run by themselves and which region is first; each is changed in its row. */
function When({ settings, admin }: { settings?: Settings; admin: boolean }) {
  const regions = useAllPages<Region>("/v1/admin/regions")
  const { save, shown } = useSave<Settings>("/v1/admin/updates/settings", "updates", ["updates"])
  const now = shown ?? settings
  const set = (change: Partial<Settings>) => now && save({ ...now, ...change })
  const automatic = useCount("automatic", now && Number(now.automatic)) > 0
  const order = now && regions.data && inOrder(regions.data, now.region_order)
  const ordered = useCount("order", order?.length)
  const move = (from: number, to: number) => {
    const next = (order ?? []).map((region) => region.id)
    next.splice(to, 0, ...next.splice(from, 1))
    set({ region_order: next })
  }
  return (
    <>
      <Panel title="Automatic updates">
        <div className="border-t border-divider">
          <SettingRow
            label="Update by itself"
            description="Checks once a day and installs a new version when there is one."
            htmlFor="automatic-updates"
          >
            <Switch
              id="automatic-updates"
              aria-label="Update by itself"
              checked={automatic}
              disabled={!admin || !now}
              onCheckedChange={(automatic) => set({ automatic })}
            />
          </SettingRow>
          {automatic && (
            <SettingRow label="Time">
              <Choice
                name="update-hour"
                title="Time"
                value={`${now?.hour ?? 0}`}
                options={optionsOf(hours)}
                onChange={(hour) => set({ hour: Number(hour) })}
                disabled={!admin || !now}
              />
            </SettingRow>
          )}
        </div>
      </Panel>
      {ordered > 1 && (
        <Panel title="Region order" info="Regions are updated one after the other, from the top.">
          <ul className="border-t border-divider" data-region-order>
            {!order &&
              Array.from({ length: ordered }, (_, n) => (
                <li key={n} className="flex min-h-12 items-center border-b border-divider">
                  <Skeleton className="h-4 w-32" />
                </li>
              ))}
            {order?.map((region, index) => (
              <li key={region.id} className="flex min-h-12 items-center gap-2 border-b border-divider text-sm">
                <span className="min-w-0 flex-1 truncate">{region.display_name}</span>
                {admin && (
                  <>
                    <Button
                      variant="ghost"
                      size="icon-lg"
                      aria-label={`Move ${region.display_name} up`}
                      disabled={index === 0}
                      onClick={() => move(index, index - 1)}
                    >
                      <ArrowUpIcon />
                    </Button>
                    <Button
                      variant="ghost"
                      size="icon-lg"
                      aria-label={`Move ${region.display_name} down`}
                      disabled={index === order.length - 1}
                      onClick={() => move(index, index + 1)}
                    >
                      <ArrowDownIcon />
                    </Button>
                  </>
                )}
              </li>
            ))}
          </ul>
        </Panel>
      )}
    </>
  )
}
