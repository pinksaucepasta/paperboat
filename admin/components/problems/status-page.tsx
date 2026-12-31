"use client"

import { useQueryClient } from "@tanstack/react-query"
import { useState } from "react"
import { toast } from "sonner"
import { ActionDialog } from "@/components/action-dialog"
import { ErrorBlock } from "@/components/error-block"
import { ChoiceField, LongField, optionsOf, TextField } from "@/components/fields"
import { Panel } from "@/components/page"
import { ActionMenu, type DialogControl } from "@/components/row-menu"
import { HoverTip } from "@/components/hover-tip"
import { StatusDot, WithDot } from "@/components/status-dot"
import { Time } from "@/components/time"
import { Button } from "@/components/button"
import { Checkbox } from "@/components/ui/checkbox"
import { Skeleton } from "@/components/ui/skeleton"
import { Label } from "@/components/label"
import { send, useApiQuery } from "@/lib/api"
import { useCount } from "@/lib/last-count"
import { cn } from "@/lib/utils"
import { useKeptHeight, useKeptRows } from "@/components/kept"
import type { Problem } from "@/lib/problems"
import { TextSkeleton } from "@/components/skeletons"

type Incident = {
  id: string
  title: string
  status: string
  impact: string
  components: string[]
  created: number
  updates: { status: string; body: string; ts: number }[]
}
type Maintenance = { id: string; title: string; components: string[]; starts: number; ends: number }
type Snapshot =
  | { configured: false }
  | {
      configured: true
      public: {
        components: { id: string; name: string; state: string; units: { id: string; name: string; state: string }[] }[]
        incidents: Incident[]
        maintenance: Maintenance[]
      }
      admin: { subscribers: number }
    }
type Shown = Extract<Snapshot, { configured: true }>

const useStatusPage = () => useApiQuery<Snapshot>(["status"], "/status/state", 30_000)

const states: Record<string, string> = {
  operational: "Operational",
  degraded: "Degraded",
  major: "Major outage",
  delayed: "No recent data",
  maintenance: "Maintenance",
}
const statuses = {
  investigating: "Investigating",
  identified: "Identified",
  monitoring: "Monitoring",
  resolved: "Resolved",
}
const impacts = { none: "None", minor: "Minor", major: "Major", critical: "Critical" }
const nameOf = (names: Record<string, string>, key: string) => names[key] ?? key
const iso = (ms: number) => new Date(ms).toISOString()

function State({ state }: { state: string }) {
  return (
    <span className="flex h-[1lh] shrink-0 items-center text-muted-foreground">
      <WithDot
        capitals
        before
        dot={
          <StatusDot
            online={state === "operational"}
            warn={state === "degraded" || state === "maintenance"}
            className={state === "major" ? "bg-destructive" : undefined}
          />
        }
      >
        <span className="trim-cap">{nameOf(states, state)}</span>
      </WithDot>
    </span>
  )
}

/** The public status page: what users see now, and what we tell them. */
export function StatusPage() {
  const query = useStatusPage()
  const page = query.data
  const length = useCount("components", page?.configured ? page.public.components.length : undefined, 4)
  // Which of them were not well, a bit each: they say so on the right.
  const bad = useCount(
    "bad",
    page?.configured
      ? page.public.components.reduce((bits, c, n) => bits + (c.state === "operational" ? 0 : 2 ** n), 0)
      : undefined,
  )
  const [list, heightOf] = useKeptRows("components", Boolean(page))
  if (query.isError && !page)
    return <ErrorBlock what="the status page" error={query.error} retry={() => query.refetch()} />
  if (page && !page.configured)
    return <p className="text-sm text-muted-foreground">This panel is not connected to a status page yet.</p>
  return (
    <>
      <Panel title="What users see now">
        <ul ref={list} className="border-t border-divider text-sm">
          {!page &&
            Array.from({ length }, (_, n) => {
              const unwell = Math.floor(bad / 2 ** n) % 2 === 1
              // Under it the parts of it that are not well, a line (18 px) each.
              const units = unwell ? Math.max(0, Math.round(((heightOf(n) ?? 0) - 39) / 18)) : 0
              return (
                <li
                  key={n}
                  style={{ height: heightOf(n) }}
                  className="flex min-h-12 flex-col justify-center border-b border-divider py-2"
                >
                  <span className="flex justify-between gap-4">
                    <TextSkeleton className="w-48" />
                    {unwell && <TextSkeleton className="w-20" />}
                  </span>
                  {Array.from({ length: units }, (_, line) => (
                    <span key={line} className="flex justify-between gap-4 text-xs">
                      <TextSkeleton line="text-xs" className="w-32" />
                      <TextSkeleton line="text-xs" className="w-16" />
                    </span>
                  ))}
                </li>
              )
            })}
          {page?.public.components.map((c) => (
            <li
              key={c.id}
              className="flex min-h-12 flex-col justify-center border-b border-divider py-2"
              data-status-component={c.id}
            >
              <span className="flex items-center justify-between gap-4">
                <span className="flex font-medium">
                  <WithDot
                    capitals
                    dot={
                      c.state === "operational" && (
                        <HoverTip label={nameOf(states, c.state)} content={<StatusDot online />} />
                      )
                    }
                  >
                    {c.name}
                  </WithDot>
                </span>
                {c.state !== "operational" && <State state={c.state} />}
              </span>
              {c.units
                .filter((u) => u.state !== "operational")
                .map((u) => (
                  <span key={u.id} className="flex items-center justify-between gap-4 text-xs text-muted-foreground">
                    {u.name}
                    <State state={u.state} />
                  </span>
                ))}
            </li>
          ))}
        </ul>
      </Panel>
      <Incidents page={page} />
      <PlannedMaintenance page={page} />
    </>
  )
}

/** Which parts of the service it is about. */
function Affected({
  page,
  value,
  onChange,
}: {
  page: Shown | undefined
  value: string[]
  onChange: (v: string[]) => void
}) {
  return (
    <fieldset className="flex flex-col gap-2 text-sm">
      <legend className="mb-2 text-xs font-medium">What is affected</legend>
      {!page && <Skeleton className="h-4 w-40" />}
      {page?.public.components.map((c) => (
        <Label key={c.id} className="flex items-center gap-2">
          <Checkbox
            checked={value.includes(c.id)}
            onCheckedChange={(on) => onChange(on === true ? [...value, c.id] : value.filter((x) => x !== c.id))}
          />
          {c.name}
        </Label>
      ))}
    </fieldset>
  )
}

/** What was published is public at once; the status service mails it afterwards. */
const published = () => void toast.success("Published")

/** Report an incident on the status page; `about` fills it in from an open problem. */
export function IncidentDialog({ about, ...control }: { about?: Problem } & DialogControl) {
  const query = useStatusPage()
  const page = query.data?.configured ? query.data : undefined
  const [title, setTitle] = useState(about?.title ?? "")
  const [body, setBody] = useState(about ? "We are looking into it." : "")
  const [status, setStatus] = useState("investigating")
  const [impact, setImpact] = useState(about?.level === "now" ? "major" : "minor")
  const [picked, setPicked] = useState<string[]>()
  const affected =
    picked ??
    page?.public.components.filter((c) => about?.title.toLowerCase().includes(c.name.toLowerCase())).map((c) => c.id) ??
    []
  return (
    <ActionDialog
      {...control}
      title="Report an incident"
      description={page && `Shown on the status page at once and mailed to ${page.admin.subscribers} subscribers.`}
      target="incident"
      submitLabel="Publish"
      pendingLabel="Publishing…"
      valid={title.trim() !== "" && body.trim() !== "" && affected.length > 0}
      run={(h) =>
        send(
          "POST",
          "/status/incidents",
          { title: title.trim(), body: body.trim(), status, impact, components: affected },
          { "idempotency-key": h.key },
        )
      }
      onDone={published}
    >
      <TextField label="Title" value={title} onChange={setTitle} maxLength={140} />
      <LongField label="What users should know" value={body} onChange={setBody} rows={3} maxLength={4000} />
      <Affected page={page} value={affected} onChange={setPicked} />
      <div className="grid gap-4 sm:grid-cols-2">
        <ChoiceField label="Where we are" value={status} onChange={setStatus} options={optionsOf(statuses)} />
        <ChoiceField label="Impact" value={impact} onChange={setImpact} options={optionsOf(impacts)} />
      </div>
    </ActionDialog>
  )
}

function UpdateDialog({ incident, ...control }: { incident: Incident } & DialogControl) {
  const [status, setStatus] = useState(incident.status)
  const [impact, setImpact] = useState(incident.impact)
  const [body, setBody] = useState("")
  return (
    <ActionDialog
      {...control}
      title={`Update “${incident.title}”`}
      target={incident.id}
      submitLabel="Publish"
      pendingLabel="Publishing…"
      valid={body.trim() !== ""}
      run={(h) =>
        send(
          "POST",
          `/status/incidents/${incident.id}/updates`,
          { status, impact, body: body.trim() },
          { "idempotency-key": h.key },
        )
      }
      onDone={published}
    >
      <LongField label="What changed" value={body} onChange={setBody} rows={3} maxLength={4000} />
      <div className="grid gap-4 sm:grid-cols-2">
        <ChoiceField label="Where we are" value={status} onChange={setStatus} options={optionsOf(statuses)} />
        <ChoiceField label="Impact" value={impact} onChange={setImpact} options={optionsOf(impacts)} />
      </div>
    </ActionDialog>
  )
}

/** A row of either list below while it loads: a title and its line. */
const LoadingRow = () => (
  <li className="flex min-h-14 flex-col justify-center border-b border-divider py-2">
    <TextSkeleton className="w-56" />
    <TextSkeleton line="text-xs" className="w-40" />
  </li>
)
const NoneLoading = () => (
  <li className="border-b border-divider py-3">
    <TextSkeleton className="w-44" />
  </li>
)

function Incidents({ page }: { page?: Shown }) {
  const [reporting, setReporting] = useState(false)
  const [updating, setUpdating] = useState<Incident>()
  const names = Object.fromEntries((page?.public.components ?? []).map((c) => [c.id, c.name]))
  const length = useCount("incidents", page?.public.incidents.length)
  const [list, height] = useKeptHeight<HTMLUListElement>("incidents", Boolean(page))
  return (
    <Panel
      title="Incidents"
      action={
        <Button size="lg" onClick={() => setReporting(true)}>
          Report an incident
        </Button>
      }
    >
      <ul
        ref={list}
        style={page ? undefined : { height }}
        className={cn("border-t border-divider text-sm", !page && "grid auto-rows-fr")}
      >
        {!page && (length ? Array.from({ length }, (_, n) => <LoadingRow key={n} />) : <NoneLoading />)}
        {page?.public.incidents.length === 0 && (
          <li className="border-b border-divider py-3 text-muted-foreground">None in the last 14 days.</li>
        )}
        {page?.public.incidents.map((i) => (
          <li key={i.id} className="flex flex-col gap-1 border-b border-divider py-3" data-incident={i.id}>
            <div className="flex items-center justify-between gap-4">
              <span className="min-w-0 font-medium wrap-anywhere">{i.title}</span>
              {i.status !== "resolved" && (
                <Button variant="outline" onClick={() => setUpdating(i)}>
                  Update
                </Button>
              )}
            </div>
            <span className="text-xs text-muted-foreground">
              {nameOf(impacts, i.impact)} impact on {i.components.map((c) => nameOf(names, c)).join(", ")}
            </span>
            {i.updates.map((u) => (
              <p key={u.ts} className="wrap-anywhere">
                {nameOf(statuses, u.status)}. {u.body}{" "}
                <span className="text-xs text-muted-foreground">
                  <Time iso={iso(u.ts)} relative />
                </span>
              </p>
            ))}
          </li>
        ))}
      </ul>
      {reporting && <IncidentDialog open onOpenChange={setReporting} />}
      {updating && <UpdateDialog incident={updating} open onOpenChange={() => setUpdating(undefined)} />}
    </Panel>
  )
}

function PlanDialog({ page, ...control }: { page: Shown } & DialogControl) {
  const [title, setTitle] = useState("")
  const [body, setBody] = useState("")
  const [starts, setStarts] = useState("")
  const [ends, setEnds] = useState("")
  const [affected, setAffected] = useState<string[]>([])
  const order = starts && ends && new Date(ends) <= new Date(starts)
  return (
    <ActionDialog
      {...control}
      title="Plan maintenance"
      target="maintenance"
      submitLabel="Plan maintenance"
      pendingLabel="Planning maintenance…"
      valid={title.trim() !== "" && Boolean(starts && ends) && !order && affected.length > 0}
      run={() =>
        send("POST", "/status/maintenance", {
          title: title.trim(),
          body: body.trim(),
          components: affected,
          starts: new Date(starts).getTime(),
          ends: new Date(ends).getTime(),
        })
      }
    >
      <TextField label="Title" value={title} onChange={setTitle} maxLength={140} />
      <div className="grid gap-4 sm:grid-cols-2">
        <TextField label="Starts" type="datetime-local" value={starts} onChange={setStarts} />
        <TextField
          label="Ends"
          type="datetime-local"
          value={ends}
          onChange={setEnds}
          wrong={Boolean(order)}
          hint={order ? "It must end after it starts." : "At most 7 days."}
        />
      </div>
      <Affected page={page} value={affected} onChange={setAffected} />
      <LongField label="Details" optional value={body} onChange={setBody} rows={3} maxLength={2000} />
    </ActionDialog>
  )
}

function PlannedMaintenance({ page }: { page?: Shown }) {
  const client = useQueryClient()
  const [planning, setPlanning] = useState(false)
  const names = Object.fromEntries((page?.public.components ?? []).map((c) => [c.id, c.name]))
  const length = useCount("maintenance", page?.public.maintenance.length)
  return (
    <Panel
      title="Maintenance"
      action={
        <Button size="lg" variant="outline" onClick={() => setPlanning(true)}>
          Plan maintenance
        </Button>
      }
    >
      <ul className="border-t border-divider text-sm">
        {!page && (length ? Array.from({ length }, (_, n) => <LoadingRow key={n} />) : <NoneLoading />)}
        {page?.public.maintenance.length === 0 && (
          <li className="border-b border-divider py-3 text-muted-foreground">Nothing planned.</li>
        )}
        {page?.public.maintenance.map((m) => (
          <li
            key={m.id}
            className="flex min-h-14 items-center gap-3 border-b border-divider py-2"
            data-maintenance={m.id}
          >
            <span className="flex min-w-0 flex-1 flex-col">
              <span className="font-medium wrap-anywhere">{m.title}</span>
              <span className="text-xs text-muted-foreground">
                <Time iso={iso(m.starts)} /> to <Time iso={iso(m.ends)} /> ·{" "}
                {m.components.map((c) => nameOf(names, c)).join(", ")}
              </span>
            </span>
            <ActionMenu
              label={`Actions for ${m.title}`}
              actions={[
                {
                  key: "cancel",
                  label: "Call off",
                  destructive: true,
                  dialog: (c) => (
                    <ActionDialog
                      {...c}
                      title={`Call off “${m.title}”?`}
                      description="It goes off the status page, and downtime counts again."
                      target={m.id}
                      destructive
                      submitLabel="Call off"
                      pendingLabel="Calling off…"
                      run={() => send("POST", `/status/maintenance/${m.id}/cancel`, {})}
                      onDone={() => void client.invalidateQueries({ queryKey: ["status"] })}
                    />
                  ),
                },
              ]}
            />
          </li>
        ))}
      </ul>
      {planning && page && <PlanDialog page={page} open onOpenChange={setPlanning} />}
    </Panel>
  )
}
