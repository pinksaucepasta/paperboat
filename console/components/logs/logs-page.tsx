"use client"

import { DownloadSimpleIcon } from "@phosphor-icons/react"
import { useInfiniteQuery } from "@tanstack/react-query"
import { useEffect, useMemo, useRef, useState } from "react"
import { ApiError, useApiQuery, useWorkspace, type Machine } from "@/lib/api"
import { billingQuery } from "@/lib/billing"
import { teamQuery } from "@/lib/teams"
import {
  activityQuery,
  flowsQuery,
  exportHref,
  rangeWindow,
  readLogFilters,
  switchView,
  writeLogFilters,
} from "@/lib/logs"
import {
  activityAreas,
  defaultLogFilters,
  logRanges,
  logViews,
  protocols,
  type LogFilters,
  type LogScope,
  type LogView,
} from "@/lib/logs-params"
import { useTimeFormat } from "@/lib/use-time-format"
import { AuditStreams } from "@/components/logs/audit-streams"
import { ActivityLog } from "@/components/logs/activity-log"
import { NetworkLog } from "@/components/logs/network-log"
import type { ListFilter } from "@/components/filters"
import { InfoTip } from "@/components/info-tip"
import { ListToolbar, UrlScope, useListScope, useUrlState } from "@/components/list-toolbar"
import { PageTabs, tabPanelProps } from "@/components/page-tabs"
import { useCurrentMachine } from "@/components/machine-shell"
import { Button } from "@/components/ui/button"
import { DropdownMenu, DropdownMenuContent, DropdownMenuItem, DropdownMenuTrigger } from "@/components/ui/dropdown-menu"
import { Input } from "@/components/ui/input"

/** The machine page's Logs tab: the same place with its machine fixed. */
export function MachineLogs() {
  const machine = useCurrentMachine()
  return (
    <UrlScope>
      <LogsPage machine={machine} />
    </UrlScope>
  )
}

/** What the views need from the place: the filters, the resolved scope, and a way to move to other filters. */
export type LogPlace = {
  filters: LogFilters
  scope: LogScope
  /** Machine column and links: off when the place is narrowed to one machine. */
  showMachine: boolean
  memberNames: ReadonlyMap<string, string | undefined>
  /** Changes the filters; `machine` also narrows the place to that machine (not on a machine's tab). */
  go: (next: LogFilters, machine?: string) => void
}

/**
 * Logs: what happened in the workspace (Activity) and the connections to its machines (Network), with
 * one filter bar, export and streaming. A machine's tab shows only its own.
 */
export function LogsPage({ machine: tabMachine }: { machine?: Machine }) {
  const workspace = useWorkspace()
  const time = useTimeFormat(60_000)
  const { scope: picked } = useListScope(tabMachine)
  // A cross-link ("Show connections") narrows to a machine through the address only, which the picked-machine
  // context does not see until the next navigation: this holds it meanwhile, until the header's pick changes
  // (any change, including back to "all machines", which is why the pick is compared during render, not stored).
  const [crossed, setCrossed] = useState<{ id: string | null } | null>(null)
  const [lastPicked, setLastPicked] = useState(picked)
  if (lastPicked !== picked) {
    setLastPicked(picked)
    setCrossed(null)
  }
  const machineId = tabMachine ? picked : crossed ? (crossed.id ?? undefined) : picked
  const [filters, setFilters] = useUrlState(readLogFilters, writeLogFilters)
  const team = workspace?.kind === "team"
  const { data: teamData } = useApiQuery({ ...teamQuery(workspace?.id ?? ""), enabled: team })
  const memberNames = useMemo(
    () => new Map(teamData?.members?.map((member) => [member.account_id, member.display_name || member.email])),
    [teamData],
  )
  // Owners, admins and auditors of a team read its streams and export its logs (teams-business.md).
  const auditor = team && ["owner", "admin", "auditor"].includes(workspace.role ?? "")
  const streaming = auditor && !tabMachine
  const view: LogView = filters.view === "streaming" && !streaming ? "activity" : filters.view

  // Another workspace's members, actions and ranges mean nothing here: a switch starts over.
  const shown = useRef(workspace?.id)
  useEffect(() => {
    if (shown.current === workspace?.id) return
    const first = shown.current === undefined // the workspace query resolving is not a switch
    shown.current = workspace?.id
    if (first) return
    setFilters(defaultLogFilters)
    if (!tabMachine) {
      // Its machine belongs to the old workspace too.
      const url = new URL(location.href)
      url.searchParams.delete("machine")
      history.replaceState(null, "", url)
      // A workspace switch is an external event: there is no render-time value to derive this from.
      // eslint-disable-next-line react-hooks/set-state-in-effect
      setCrossed({ id: null })
    }
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [workspace?.id])

  // Fixed once the clock is known (`now` is 0 until hydrated) or the range changes, so the list's key does not move every minute.
  const clockKnown = time.now > 0
  const range = useMemo(
    () => rangeWindow(filters, time.now),
    // eslint-disable-next-line react-hooks/exhaustive-deps
    [filters.range, filters.since, filters.until, clockKnown],
  )
  const place: LogPlace = {
    filters: { ...filters, view },
    scope: { workspace: workspace?.id ?? "", machineId, filters: { ...filters, view }, ...range },
    showMachine: !machineId,
    memberNames,
    go: (next, machine) => {
      if (machine && !tabMachine) {
        const url = new URL(location.href)
        url.searchParams.set("machine", machine)
        history.replaceState(null, "", url)
        setCrossed({ id: machine })
      }
      setFilters(next)
    },
  }
  const activity = useInfiniteQuery({
    ...activityQuery(place.scope),
    enabled: Boolean(workspace) && view === "activity",
  })
  const flows = useInfiniteQuery({ ...flowsQuery(place.scope), enabled: Boolean(workspace) && view === "network" })
  // A plan without flow logs has nothing to export (the Network view shows the upgrade instead).
  const noFlowPlan = view === "network" && flows.error instanceof ApiError && flows.error.code === "plan_required"
  const retention = (view === "network" ? flows : activity).data?.pages[0]?.retention_days
  const set = (patch: Partial<LogFilters>) => setFilters({ ...filters, view, ...patch })

  const tabs = (Object.keys(logViews) as LogView[])
    .filter((id) => id !== "streaming" || streaming)
    .map((id) => ({ id, title: logViews[id] }))
  const chips = useLogFilters({ filters, set, memberNames: team ? memberNames : undefined, view, retention })

  return (
    <section className="flex flex-col gap-6" data-logs-view={view}>
      <PageTabs label="Logs" tabs={tabs} value={view} onChange={(next) => setFilters(switchView(filters, next))} />
      <div {...tabPanelProps(view)} className="flex flex-col gap-3">
        {view !== "streaming" && !noFlowPlan && (
          <ListToolbar
            search={
              view === "activity"
                ? { value: filters.q, onChange: (q) => set({ q }), placeholder: "Search activity" }
                : undefined
            }
            filters={chips}
          >
            {auditor && (
              <DropdownMenu>
                <DropdownMenuTrigger render={<Button variant="outline" size="lg" />}>
                  <DownloadSimpleIcon data-icon="inline-start" />
                  Export
                </DropdownMenuTrigger>
                <DropdownMenuContent align="end" className="w-max">
                  <DropdownMenuItem render={<a href={exportHref(place.scope, "csv")} download />}>
                    CSV (spreadsheets)
                  </DropdownMenuItem>
                  <DropdownMenuItem render={<a href={exportHref(place.scope, "json")} download />}>
                    JSON
                  </DropdownMenuItem>
                </DropdownMenuContent>
              </DropdownMenu>
            )}
          </ListToolbar>
        )}
        {view === "activity" && <ActivityLog place={place} query={activity} />}
        {view === "network" && <NetworkLog place={place} query={flows} />}
        {view === "streaming" && workspace && (
          <AuditStreams team={workspace.id} canConfigure={workspace.role !== "auditor"} />
        )}
      </div>
    </section>
  )
}

const without = (options: Record<string, string>, key: string) =>
  Object.fromEntries(Object.entries(options).filter(([value]) => value !== key))

/** Area or protocol (the view's own), then member, time and result, which both logs share. */
function useLogFilters({
  filters,
  set,
  memberNames,
  view,
  retention,
}: {
  filters: LogFilters
  set: (patch: Partial<LogFilters>) => void
  /** Days the plan keeps: a custom range starts no earlier. */
  retention?: number
  /** Undefined in a personal workspace, where everything is yours. */
  memberNames?: ReadonlyMap<string, string | undefined>
  view: LogView
}): ListFilter[] {
  const time = useTimeFormat()
  // The viewer's zone is known only once hydrated; until then the fields stay empty.
  const local = (iso: string) => (iso && time.now ? toLocalInput(iso) : "")
  const earliest =
    retention && time.now ? toLocalInput(new Date(time.now - retention * 86_400_000).toISOString()) : undefined
  const date = (label: string, key: "since" | "until") => (
    <Input
      type="datetime-local"
      aria-label={label}
      className="h-8 w-auto"
      min={earliest}
      value={local(filters[key])}
      onChange={(event) => set({ [key]: fromLocalInput(event.target.value) })}
    />
  )
  return [
    view === "activity"
      ? {
          key: "area",
          label: "Area",
          value: filters.area === "all" ? undefined : filters.area,
          options: without(activityAreas, "all"),
          onChange: (area) => set({ area: (area ?? "all") as LogFilters["area"] }),
        }
      : {
          key: "protocol",
          label: "Protocol",
          value: filters.protocol === "all" ? undefined : filters.protocol,
          options: without(protocols, "all"),
          onChange: (protocol) => set({ protocol: (protocol ?? "all") as LogFilters["protocol"] }),
        },
    {
      key: "member",
      label: "Member",
      value: filters.member,
      valueLabel: "One member",
      options: Object.fromEntries([...(memberNames ?? [])].map(([id, name]) => [id, name ?? id])),
      onChange: (member) => set({ member: member ?? "" }),
    },
    {
      key: "range",
      label: "Time",
      value: filters.range === "all" ? undefined : filters.range,
      options: without(logRanges, "all"),
      onChange: (range) => {
        // A custom range starts as the last 24 hours, to edit from.
        const custom = range === "custom" && time.now
        set({
          range: (range ?? "all") as LogFilters["range"],
          since: custom ? new Date(time.now - 86_400_000).toISOString() : "",
          until: "",
        })
      },
      extra: filters.range === "custom" && (
        <span className="flex flex-wrap items-center gap-1.5 text-sm text-muted-foreground">
          {date("From", "since")}
          to
          {date("Until", "until")}
        </span>
      ),
    },
    {
      key: "result",
      label: "Result",
      value: filters.denied ? "denied" : undefined,
      options: { denied: "Denied" },
      onChange: (result) => set({ denied: result === "denied" }),
    },
    // Set from an event's details ("Show events like this"); the chip only removes it.
    { key: "action", label: "Event", value: filters.action, options: {}, onChange: () => set({ action: "" }) },
  ]
}

/** "2026-12-09T14:05" in the viewer's zone, as a datetime-local input shows it. */
function toLocalInput(iso: string) {
  const date = new Date(iso)
  return new Date(date.getTime() - date.getTimezoneOffset() * 60_000).toISOString().slice(0, 16)
}

const fromLocalInput = (value: string) => (value ? new Date(value).toISOString() : "")

/** What the log's Time column says behind its ⓘ: how long the plan keeps it, and how fresh connections are. */
export function LogsInfo({ days, live }: { days?: number; live?: string }) {
  const workspace = useWorkspace()
  const { data: billing } = useApiQuery(billingQuery(workspace))
  const team = workspace?.kind === "team"
  const plan = billing?.product?.name ?? (team ? "Team" : "Free")
  if (!days) return null
  return (
    <span data-logs-retention={days} className="inline-flex">
      <InfoTip label="About these logs">
        {live && <span>{live}</span>}
        <span>
          Kept for {days} days on {plan}.{team && " Stream to S3 or HTTPS to keep longer."}
        </span>
      </InfoTip>
    </span>
  )
}
