"use client"

import Link from "next/link"
import { ErrorBlock } from "@/components/error-block"
import { RecordLink, regionHref } from "@/components/links"
import { Panel } from "@/components/page"
import { HoverTip } from "@/components/hover-tip"
import { StatusDot, WithDot } from "@/components/status-dot"
import { useApiQuery, useCan, useFeature, type Data, type Schemas } from "@/lib/api"
import { count, formatBytes, formatCount } from "@/lib/format"
import { useCount } from "@/lib/last-count"
import { useKeptHeight } from "@/components/kept"
import { useAllPages } from "@/lib/paging"
import { serviceMachines, type ServicePart } from "@/lib/main-servers"
import { regionState, regionStateLabel } from "@/lib/selfhost"
import { cn } from "@/lib/utils"
import { TextSkeleton } from "@/components/skeletons"

/** The first page: whether the service works now, and how many there are of everything. Each line opens its page. */
export function Overview() {
  const operate = useCan("operate")
  return (
    <>
      <Numbers />
      {operate && <Service />}
      {operate && <Regions />}
    </>
  )
}

const row =
  "relative flex min-h-12 flex-col justify-center gap-0.5 border-b border-divider py-2 text-sm sm:flex-row sm:items-center sm:gap-3"
/** A link that opens from anywhere on its row. */
const whole =
  "min-w-0 rounded-sm font-medium outline-none after:absolute after:inset-0 hover:underline focus-visible:after:ring-2 focus-visible:after:ring-ring/30"
const wholeLine = `${whole} truncate`

type Part = ServicePart

const regionPart = (r: Schemas["OperatorRegion"]): Part => {
  const state = regionState({ enabled: r.enabled, total: r.servers, ready: r.servers - r.down })
  return {
    key: r.id,
    name: r.display_name,
    href: regionHref(r.id),
    note: [
      count(r.machines, "machine", "machines"),
      r.load_percent !== undefined && `${Math.round(r.load_percent)}% busy`,
    ]
      .filter(Boolean)
      .join(", "),
    ...(state === "off"
      ? { state: "Off", tone: "later" }
      : state === "no_nodes"
        ? { state: regionStateLabel.no_nodes, tone: "later" }
        : state === "degraded" || state === "not_ready"
          ? { state: `${r.down} of ${r.servers} not answering`, tone: state === "not_ready" ? "now" : "today" }
          : { state: count(r.servers, "node running", "nodes running"), tone: "ok" }),
  }
}

type MainServers = Data<"/v1/admin/main-servers">

/** A part while it loads, as `PartRow` draws one. */
const PartLoading = ({ alwaysState }: { alwaysState?: boolean }) => (
  <li className={row}>
    <div className="flex min-w-0 flex-col sm:flex-1">
      <TextSkeleton className="w-32" />
      <TextSkeleton line="text-xs" className="w-40" />
    </div>
    {alwaysState && <TextSkeleton className="w-28" />}
  </li>
)

function PartRow({ part: p, alwaysState }: { part: Part; alwaysState?: boolean }) {
  return (
    <li className={row}>
      <span className="flex min-w-0 flex-col sm:flex-1">
        <WithDot
          capitals
          dot={
            <HoverTip
              label={p.state}
              content={<StatusDot online={p.tone === "ok"} warn={p.tone === "today"} bad={p.tone === "now"} />}
            />
          }
        >
          <Link href={p.href} className={wholeLine} title={p.name}>
            {p.name}
          </Link>
        </WithDot>
        {p.note && (
          <span className="truncate text-xs text-muted-foreground" title={p.note}>
            {p.note}
          </span>
        )}
      </span>
      {(alwaysState || p.tone !== "ok") && (
        <span className="min-w-0 wrap-anywhere text-muted-foreground sm:max-w-[55%] sm:shrink-0 sm:text-right">
          {p.state}
        </span>
      )}
    </li>
  )
}

/** The machines that run this installation, plus any database or storage elsewhere. */
function Service() {
  const status = useApiQuery<Data<"/v1/admin/status">>(["server-status"], "/v1/admin/status", 60_000)
  const mains = useApiQuery<MainServers>(["main-servers"], "/v1/admin/main-servers", 60_000)
  const ready = status.data?.readiness === "ready"
  const server: Part = {
    key: "server",
    name: "Server",
    note: status.data?.build.version,
    href: "/servers",
    state: ready ? "Running" : "Not ready",
    tone: ready ? "ok" : "now",
  }
  const parts: Part[] | undefined = status.data && mains.data ? serviceMachines(mains.data, server) : undefined
  const length = useCount("servers", parts?.length, 1)
  const failed = [status, mains].find((q) => q.isError && !q.data)
  if (failed) return <ErrorBlock what="the servers" error={failed.error!} retry={() => failed.refetch()} />
  return (
    <Panel title="Servers">
      <ul
        className={cn("grid grid-cols-1 border-t border-divider", length > 1 && "sm:grid-cols-2 sm:gap-x-10")}
        data-service={parts?.length}
      >
        {!parts && Array.from({ length }, (_, n) => <PartLoading key={n} />)}
        {parts?.map((p) => (
          <PartRow key={p.key} part={p} />
        ))}
      </ul>
    </Panel>
  )
}

/** One row per region with its nodes and machines; hidden when there is none. */
function Regions() {
  const regions = useAllPages<Schemas["OperatorRegion"]>("/v1/admin/regions", 60_000)
  const length = useCount("regions", regions.data?.length, 1)
  if (regions.isError && !regions.data)
    return <ErrorBlock what="the regions" error={regions.error} retry={() => regions.refetch()} />
  if (length === 0) return null
  return (
    <Panel title="Regions">
      <ul
        className="grid grid-cols-1 border-t border-divider sm:grid-cols-2 sm:gap-x-10"
        data-regions={regions.data?.length}
      >
        {!regions.data && Array.from({ length }, (_, n) => <PartLoading key={n} alwaysState />)}
        {regions.data?.map((r) => (
          <PartRow key={r.id} part={regionPart(r)} alwaysState />
        ))}
      </ul>
    </Panel>
  )
}

type Figure = { title: string; href: string; value?: string; wrong?: boolean; notes: React.ReactNode[] }

/** What stands under a figure, which can take two lines on a phone. */
function Notes({ of, loading, notes }: { of: string; loading: boolean; notes: React.ReactNode[] }) {
  const [box, height] = useKeptHeight(`notes-${of}`, !loading)
  return (
    <div
      ref={box}
      style={loading ? { height } : undefined}
      className="flex min-h-4 flex-wrap gap-x-1 text-xs text-muted-foreground"
    >
      {loading && !notes.length && <TextSkeleton line="text-xs" className="w-24" />}
      {notes.map((note, i) => (
        <span key={i}>
          {note}
          {i < notes.length - 1 && ","}
        </span>
      ))}
    </div>
  )
}

/** What there is of everything, as far as the role may see it. */
function Numbers() {
  const query = useApiQuery<Data<"/v1/admin/overview">>(["overview"], "/v1/admin/overview", 60_000)
  const sells = useFeature("billing")
  const publishes = useFeature("releases")
  const people = useCan("people")
  const operate = useCan("operate")
  const released = useCount("release", query.data && Number(Boolean(query.data.release)), 1) > 0
  if (query.isError && !query.data)
    return <ErrorBlock what="the numbers" error={query.error} retry={() => query.refetch()} />
  const d = query.data
  const newOnes = (n: number) => n > 0 && `${formatCount(n)} new this week`
  const customers = (title: string, href: string, c?: Schemas["OperatorOverviewCustomers"]): Figure[] =>
    people ? [{ title, href, value: c && formatCount(c.total), notes: [c && newOnes(c.new_week)] }] : []
  const unpaid = { users: d?.users?.unpaid ?? 0, teams: d?.teams?.unpaid ?? 0 }
  const figures: Figure[] = [
    ...customers("Users", "/users", d?.users),
    ...customers("Teams", "/teams", d?.teams),
    {
      title: "Machines",
      href: "/machines",
      value: d && formatCount(d.machines.total),
      notes: d
        ? [
            <RecordLink key="online" href="/machines?state=online">
              {formatCount(d.machines.online)} online
            </RecordLink>,
            newOnes(d.machines.new_week),
          ]
        : [],
    },
    ...(operate
      ? [
          {
            title: "Direct traffic",
            href: "/machines",
            value: d?.traffic_month && formatBytes(d.traffic_month.direct_bytes),
            notes: ["This month, between machines"],
          },
          {
            title: "Relay traffic",
            href: "/regions",
            value: d?.traffic_month && formatBytes(d.traffic_month.relay_bytes),
            notes: ["This month, through your relays"],
          },
          {
            title: "Edge traffic",
            href: "/regions",
            value: d?.traffic_month && formatBytes(d.traffic_month.edge_bytes),
            notes: ["This month, through your tunnels"],
          },
        ]
      : []),
    ...(publishes && operate && released
      ? [
          {
            title: "Current release",
            href: "/releases",
            value: d?.release?.version,
            notes: [
              d?.release &&
                d.release.machines > 0 &&
                `${Math.floor((d.release.updated / d.release.machines) * 100)}% of machines updated`,
            ],
          },
        ]
      : []),
    ...(sells && people
      ? [
          {
            title: "Failed payments",
            href: unpaid.users || !unpaid.teams ? "/users?state=unpaid" : "/teams?state=unpaid",
            value: d && formatCount(unpaid.users + unpaid.teams),
            wrong: unpaid.users + unpaid.teams > 0,
            notes: [
              unpaid.users > 0 && (
                <RecordLink key="users" href="/users?state=unpaid">
                  {count(unpaid.users, "user", "users")}
                </RecordLink>
              ),
              unpaid.teams > 0 && (
                <RecordLink key="teams" href="/teams?state=unpaid">
                  {count(unpaid.teams, "team", "teams")}
                </RecordLink>
              ),
            ],
          },
        ]
      : []),
  ]
  return (
    <Panel title="Numbers">
      {/* Four fit one row (two by two on a phone); more wrap in threes. Never one alone. */}
      <ul
        className={cn(
          "grid grid-cols-2 gap-x-10 border-t border-divider",
          figures.length === 4 ? "sm:grid-cols-4" : "sm:grid-cols-3",
        )}
        data-figures={d && figures.length}
      >
        {figures.map((f) => (
          <li key={f.title} className="relative flex min-w-0 flex-col gap-1 border-b border-divider py-3">
            <Link
              href={f.href}
              className="rounded-sm text-sm text-muted-foreground outline-none after:absolute after:inset-0 hover:underline focus-visible:after:ring-2 focus-visible:after:ring-ring/30"
            >
              {f.title}
            </Link>
            <div
              className={`truncate text-xl font-semibold tabular-nums ${f.wrong ? "text-destructive" : ""}`}
              title={f.value}
            >
              {f.value ?? <TextSkeleton line="text-xl" className="w-20" />}
            </div>
            <Notes of={f.title} loading={!d} notes={f.notes.filter(Boolean)} />
          </li>
        ))}
      </ul>
    </Panel>
  )
}
