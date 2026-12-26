"use client"

import Link from "next/link"
import { useState } from "react"
import { Button } from "@/components/button"
import { ErrorBlock } from "@/components/error-block"
import { RecordLink, regionHref } from "@/components/links"
import { Panel } from "@/components/page"
import { HoverTip } from "@/components/hover-tip"
import { StatusDot } from "@/components/status-dot"
import { LevelDot } from "@/components/problems/level-dot"
import { Time } from "@/components/time"
import { Skeleton } from "@/components/ui/skeleton"
import { ApiError, useApiQuery, useCan, useFeature, type Data, type Schemas } from "@/lib/api"
import { count, formatBytes, formatCount } from "@/lib/format"
import { useAllPages } from "@/lib/paging"
import { fullestDisk, partNames, runs } from "@/lib/main-servers"
import { useOpenProblems } from "@/lib/problems"
import { cn } from "@/lib/utils"

/** The first page: whether the service works now, and how many there are of everything. Each line opens its page. */
export function Overview() {
  const operate = useCan("operate")
  return (
    <>
      {operate && <NewestProblems />}
      {operate && <Service />}
      <Numbers />
    </>
  )
}

const row = "relative flex min-h-12 items-center gap-3 border-b border-divider py-2 text-sm"
/** A link that opens from anywhere on its row. */
const whole =
  "min-w-0 rounded-sm font-medium wrap-anywhere outline-none after:absolute after:inset-0 hover:underline focus-visible:after:ring-2 focus-visible:after:ring-ring/30"

const shownProblems = 3

function NewestProblems() {
  const { open, query } = useOpenProblems()
  // A server that does not look at its own installation has no list to show.
  if (query.error instanceof ApiError && query.error.code === "not_on_this_server") return null
  if (query.isError && !query.data)
    return <ErrorBlock what="the problems" error={query.error} retry={() => query.refetch()} />
  return (
    <Panel title={open?.length ? count(open.length, "open problem", "open problems") : "Problems"}>
      <ul className="border-t border-divider" data-open-problems={open?.length}>
        {!open && (
          <li className={row}>
            <Skeleton className="h-4 w-72 max-w-full" />
          </li>
        )}
        {open?.slice(0, shownProblems).map((p) => (
          <li key={p.key} className={row}>
            <LevelDot tone={p.level} />
            <span className="flex min-w-0 flex-1 flex-col">
              <Link href="/overview?tab=problems" className={whole}>
                {p.title}
              </Link>
              <span className="text-xs wrap-anywhere text-muted-foreground">{p.detail}</span>
            </span>
            <span className="shrink-0 text-xs text-muted-foreground max-sm:hidden">
              <Time iso={new Date(p.since).toISOString()} relative />
            </span>
          </li>
        ))}
        {open?.length === 0 && (
          <li className={row}>
            <StatusDot online />
            <span className="text-muted-foreground">Nothing is wrong right now.</span>
          </li>
        )}
      </ul>
      {open && open.length > shownProblems && (
        <Link
          href="/overview?tab=problems"
          className="w-fit rounded-sm text-sm text-muted-foreground underline-offset-4 outline-none hover:underline focus-visible:ring-2 focus-visible:ring-ring/30"
        >
          {open.length - shownProblems} more
        </Link>
      )}
    </Panel>
  )
}

type Part = {
  key: string
  name: string
  note?: string
  load?: string
  state: string
  tone: "ok" | "now" | "today" | "later"
  href: string
}

const regionPart = (r: Schemas["OperatorRegion"]): Part => ({
  key: r.id,
  name: r.display_name,
  href: regionHref(r.id),
  note: [
    count(r.machines, "machine", "machines"),
    r.load_percent !== undefined && `${Math.round(r.load_percent)}% busy`,
  ]
    .filter(Boolean)
    .join(", "),
  ...(!r.enabled
    ? { state: "Off", tone: "later" }
    : r.servers === 0
      ? { state: "No nodes", tone: "today" }
      : r.down > 0
        ? { state: `${r.down} of ${r.servers} not answering`, tone: r.down === r.servers ? "now" : "today" }
        : { state: count(r.servers, "node running", "nodes running"), tone: "ok" }),
})

type MainServers = Data<"/v1/admin/main-servers">

/** "Processor 9%, memory 55%, disk 41%", as far as the machine reports them. */
const load = (m: MainServers["machines"][number]) =>
  [
    m.cpu_percent !== undefined && `Processor ${Math.round(m.cpu_percent)}%`,
    m.memory_bytes &&
      m.memory_used_bytes !== undefined &&
      `memory ${Math.round((m.memory_used_bytes / m.memory_bytes) * 100)}%`,
    m.disks.length > 0 && `disk ${fullestDisk(m.disks)}`,
  ]
    .filter(Boolean)
    .join(", ")

/** Each machine that runs a part of the server, with what it runs. A node's machine is in its region. */
function machineParts(own: MainServers, server: Part): Part[] {
  const machines = own.machines
    .filter((m) => m.parts.some((part) => part !== "node"))
    .map((m): Part => {
      const [state, tone] = m.silent
        ? (["Not answering", "now"] as const)
        : m.parts.includes("server") && server.tone !== "ok"
          ? (["Server not ready", "now"] as const)
          : m.problems
            ? (["Has a problem", "today"] as const)
            : (["Running", "ok"] as const)
      const href = `/servers?machine=${encodeURIComponent(m.machine_id)}`
      return { key: m.machine_id, name: m.name, href, note: runs(m.parts), load: load(m), state, tone }
    })
  const away = own.elsewhere.map((e): Part => ({
    key: e.kind,
    name: partNames[e.kind],
    href: "/servers",
    note: e.address,
    ...(e.reachable ? { state: "Running", tone: "ok" } : { state: "Not answering", tone: "now" }),
  }))
  return [...(own.machines.some((m) => m.parts.includes("server")) ? [] : [server]), ...machines, ...away]
}

const shownParts = 10

/** The parts of the service, each with its state. */
function Service() {
  const [all, setAll] = useState(false)
  const status = useApiQuery<Data<"/v1/admin/status">>(["server-status"], "/v1/admin/status", 60_000)
  const regions = useAllPages<Schemas["OperatorRegion"]>("/v1/admin/regions", "items", 60_000)
  const mains = useApiQuery<MainServers>(["main-servers"], "/v1/admin/main-servers", 60_000)
  const failed = [status, regions, mains].find((q) => q.isError && !q.data)
  if (failed) return <ErrorBlock what="the service" error={failed.error!} retry={() => failed.refetch()} />
  const ready = status.data?.readiness === "ready"
  const mailOff = status.data?.configuration?.mail_mode === "off"
  const mail: Part = {
    key: "mail",
    name: "Mail",
    note: mailOff ? "No mail server is set" : undefined,
    href: "/settings",
    state: mailOff ? "Off" : "Running",
    tone: mailOff ? "later" : "ok",
  }
  const server: Part = {
    key: "server",
    name: "Server",
    note: status.data?.build.version,
    href: "/servers",
    state: ready ? "Running" : "Not ready",
    tone: ready ? "ok" : "now",
  }
  const parts: Part[] | undefined =
    status.data && regions.data && mains.data
      ? [...machineParts(mains.data, server), mail, ...regions.data.map(regionPart)]
      : undefined
  // What is wrong is never behind the button.
  const wrong = (p: Part) => p.tone === "now" || p.tone === "today"
  const sorted = parts && [...parts.filter(wrong), ...parts.filter((p) => !wrong(p))]
  const rows = all ? sorted : sorted?.slice(0, Math.max(shownParts, parts!.filter(wrong).length))
  return (
    <Panel title="Service">
      <ul className="grid border-t border-divider sm:grid-cols-2 sm:gap-x-10" data-service={parts?.length}>
        {!parts &&
          [0, 1, 2, 3].map((n) => (
            <li key={n} className={row}>
              <Skeleton className="h-4 w-48" />
            </li>
          ))}
        {rows?.map((p) => (
          <li key={p.key} className={row}>
            <span className="flex min-w-0 flex-1 flex-col">
              <span className="flex min-w-0 items-center gap-2">
                <Link href={p.href} className={whole}>
                  {p.name}
                </Link>
                <HoverTip
                  label={p.state}
                  content={
                    <StatusDot
                      online={p.tone === "ok"}
                      warn={p.tone === "today"}
                      bad={p.tone === "now"}
                      letters="mixed"
                    />
                  }
                />
              </span>
              {[p.note, p.load].map(
                (line) =>
                  line && (
                    <span key={line} className="text-xs wrap-anywhere text-muted-foreground">
                      {line}
                    </span>
                  ),
              )}
            </span>
            {/* The dot says running and off; anything else needs its word. */}
            {p.state !== "Running" && p.state !== "Off" && (
              <span className="shrink-0 text-muted-foreground">{p.state}</span>
            )}
          </li>
        ))}
      </ul>
      {parts && parts.length > shownParts && (
        <Button variant="secondary" className="self-start" onClick={() => setAll(!all)}>
          {all ? "Show fewer" : `Show all ${parts.length}`}
        </Button>
      )}
    </Panel>
  )
}

type Figure = { title: string; href: string; value: string; wrong?: boolean; notes: React.ReactNode[] }

/** What there is of everything, as far as the role may see it. */
function Numbers() {
  const query = useApiQuery<Data<"/v1/admin/overview">>(["overview"], "/v1/admin/overview", 60_000)
  const sells = useFeature("billing")
  const publishes = useFeature("releases")
  if (query.isError && !query.data)
    return <ErrorBlock what="the numbers" error={query.error} retry={() => query.refetch()} />
  const d = query.data
  const newOnes = (n: number) => n > 0 && `${formatCount(n)} new this week`
  const customers = (title: string, href: string, c?: Schemas["OperatorOverviewCustomers"]): Figure[] =>
    c ? [{ title, href, value: formatCount(c.total), notes: [newOnes(c.new_week)] }] : []
  const unpaid = { users: d?.users?.unpaid ?? 0, teams: d?.teams?.unpaid ?? 0 }
  const figures: Figure[] | undefined = d && [
    ...customers("Users", "/users", d.users),
    ...customers("Teams", "/teams", d.teams),
    {
      title: "Machines",
      href: "/machines",
      value: formatCount(d.machines.total),
      notes: [
        <RecordLink key="online" href="/machines?state=online">
          {formatCount(d.machines.online)} online
        </RecordLink>,
        newOnes(d.machines.new_week),
      ],
    },
    ...(d.traffic_month_bytes !== undefined
      ? [
          {
            title: "Traffic this month",
            href: "/regions",
            value: formatBytes(d.traffic_month_bytes),
            notes: ["Through your nodes. Direct traffic between machines is not counted."],
          },
        ]
      : []),
    ...(publishes && d.release
      ? [
          {
            title: "Current release",
            href: "/releases",
            value: d.release.version,
            notes: [
              d.release.machines > 0 &&
                `${Math.floor((d.release.updated / d.release.machines) * 100)}% of machines updated`,
            ],
          },
        ]
      : []),
    ...(sells && d.users
      ? [
          {
            title: "Failed payments",
            href: unpaid.users || !unpaid.teams ? "/users?state=unpaid" : "/teams?state=unpaid",
            value: formatCount(unpaid.users + unpaid.teams),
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
          figures?.length === 4 ? "sm:grid-cols-4" : "sm:grid-cols-3",
        )}
        data-figures={figures?.length}
      >
        {!figures &&
          [0, 1, 2].map((n) => (
            <li key={n} className="border-b border-divider py-3">
              <Skeleton className="h-14 w-24" />
            </li>
          ))}
        {figures?.map((f) => (
          <li key={f.title} className="relative flex min-w-0 flex-col gap-1 border-b border-divider py-3">
            <Link
              href={f.href}
              className="rounded-sm text-sm text-muted-foreground outline-none after:absolute after:inset-0 hover:underline focus-visible:after:ring-2 focus-visible:after:ring-ring/30"
            >
              {f.title}
            </Link>
            <span className={`text-xl font-semibold wrap-anywhere tabular-nums ${f.wrong ? "text-destructive" : ""}`}>
              {f.value}
            </span>
            <span className="flex min-h-4 flex-wrap gap-x-1 text-xs text-muted-foreground">
              {f.notes.filter(Boolean).map((note, i, all) => (
                <span key={i}>
                  {note}
                  {i < all.length - 1 && ","}
                </span>
              ))}
            </span>
          </li>
        ))}
      </ul>
    </Panel>
  )
}
