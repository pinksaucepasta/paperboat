"use client"

import { useRouter } from "next/navigation"
import { BugReportsList } from "@/components/customers/bug-reports"
import { ErrorsList } from "@/components/customers/errors"
import { CursorTable } from "@/components/cursor-table"
import { Name } from "@/components/data-table"
import { ListToolbar } from "@/components/list-toolbar"
import { errorHref, RecordLink, trackerHref } from "@/components/links"
import { Page, Tabbed } from "@/components/page"
import { Time } from "@/components/time"
import { useFeature, type Data } from "@/lib/api"
import { useCursorList } from "@/lib/paging"
import { capital, formatCount } from "@/lib/format"
import { referenceIn, requestIn } from "@/lib/error-search"
import { useTab, useUrlParam, useUrlSearch } from "@/lib/url-state"

/** Every error people were shown, found by what they quote, the bug reports they sent, and every failure the error tracker has, where one is connected. */
export default function ErrorsPage() {
  const router = useRouter()
  const tracker = useFeature("error_tracker")
  const [typed, setTyped, asked] = useUrlSearch("q")
  const [tab, setTab] = useTab(
    tracker ? (["shown", "reports", "tracker", "slow", "logs"] as const) : (["shown", "reports"] as const),
  )
  const [show, setShow] = useUrlParam("show", "failures")
  const [part, setPart] = useUrlParam("part", "")
  const [level, setLevel] = useUrlParam("level", "")
  const [hours, setHours] = useUrlParam("hours", "")
  const logs = tab === "logs"
  const request = requestIn(asked)
  const search = (text: string) => {
    const reference = referenceIn(text)
    if (reference && !logs) router.push(errorHref(reference))
    else setTyped(text)
  }
  const list =
    asked && !request ? (
      <p className="py-12 text-center text-sm text-muted-foreground">
        Not a reference. It starts with support_ or request_ and is best pasted whole.
      </p>
    ) : (
      <ErrorsList q={request} failures={!request && show === "failures"} />
    )
  return (
    <Page title="Errors">
      <ListToolbar
        search={{
          value: typed,
          onChange: search,
          placeholder: logs ? "Search the log" : "Paste a reference (support_…, request_…)",
        }}
        filters={
          logs
            ? [
                {
                  key: "part",
                  label: "Part",
                  value: part || undefined,
                  onChange: (v) => setPart(v ?? ""),
                  options: logParts,
                },
                {
                  key: "level",
                  label: "Level",
                  value: level || undefined,
                  onChange: (v) => setLevel(v ?? ""),
                  options: { warn: "Warnings and errors", error: "Errors" },
                },
                {
                  key: "hours",
                  label: "When",
                  value: hours || undefined,
                  onChange: (v) => setHours(v ?? ""),
                  options: { "1": "Last hour", "24": "Last 24 hours" },
                },
              ]
            : asked || tab !== "shown"
              ? []
              : [
                  {
                    key: "show",
                    label: "Show",
                    value: show,
                    onChange: (v) => setShow(v ?? "failures"),
                    options: { failures: "Failures", all: "Failures and refusals" },
                    required: true,
                  },
                ]
        }
      />
      {!asked || logs ? (
        <Tabbed
          label="Errors"
          value={tab}
          onChange={setTab}
          tabs={[
            { id: "shown", title: "Shown to people" },
            { id: "reports" as const, title: "Bug reports" },
            ...(tracker
              ? ([
                  { id: "tracker", title: "All failures" },
                  { id: "slow", title: "Slow requests" },
                  { id: "logs", title: "Logs" },
                ] as const)
              : []),
          ]}
        >
          {tab === "reports" ? (
            <BugReportsList />
          ) : tab === "tracker" ? (
            <TrackerIssues />
          ) : tab === "slow" ? (
            <SlowRequests />
          ) : logs ? (
            <Logs filter={{ q: asked, part, level, hours }} />
          ) : (
            list
          )}
        </Tabbed>
      ) : (
        list
      )}
    </Page>
  )
}

type Issue = Data<"/v1/admin/sentry/issues">["items"][number]

/** The issues of the error tracker, also those no user was shown. */
function TrackerIssues() {
  const router = useRouter()
  const list = useCursorList<Data<"/v1/admin/sentry/issues">>("/v1/admin/sentry/issues", {}, { refetchMs: 60_000 })
  return (
    <CursorTable
      what="the error tracker’s issues"
      list={list}
      rows={(d) => d.items}
      rowKey={(i: Issue) => `${i.project}/${i.id}`}
      empty="No errors."
      columns={[
        {
          header: "Issue",
          cell: (i) => (
            <Name onOpen={() => router.push(trackerHref(i.project, i.id))} title={i.title || i.short_id || i.id} />
          ),
        },
        // What broke gets the room: the level and, on a narrower window, the state are on the issue's page.
        { header: "Project", className: "hidden w-40 lg:table-cell xl:w-[20%]", cell: (i) => i.project },
        { header: "State", className: "hidden w-28 xl:table-cell xl:w-[12%]", cell: (i) => capital(i.status) },
        { header: "Times", className: "w-20 sm:w-24 xl:w-[10%]", cell: (i) => formatCount(i.count) },
        {
          header: "First seen",
          className: "hidden w-32 xl:table-cell xl:w-[14%]",
          cell: (i) => <Time iso={i.first_seen} relative />,
        },
        {
          header: "Last seen",
          className: "hidden w-32 sm:table-cell xl:w-[14%]",
          cell: (i) => <Time iso={i.last_seen} relative />,
        },
      ]}
    />
  )
}

type SlowRequest = Data<"/v1/admin/sentry/slow-requests">["items"][number]

const formatDuration = (ms: number) => (ms < 1000 ? `${Math.round(ms)} ms` : `${(ms / 1000).toFixed(1)} s`)

/** What the programs recorded of their requests and pages, the slowest first; each opens in the error tracker. */
function SlowRequests() {
  const list = useCursorList<Data<"/v1/admin/sentry/slow-requests">>(
    "/v1/admin/sentry/slow-requests",
    {},
    { refetchMs: 60_000 },
  )
  return (
    <CursorTable
      what="the slow requests"
      list={list}
      rows={(d) => d.items}
      rowKey={(r: SlowRequest) => r.url}
      empty="Nothing recorded yet."
      columns={[
        {
          header: "Request or page",
          cell: (r) => <Name onOpen={() => window.open(r.url, "_blank", "noopener,noreferrer")} title={r.name} />,
        },
        { header: "Part", className: "hidden w-40 lg:table-cell xl:w-[16%]", cell: (r) => r.project },
        { header: "Typical", className: "w-20 sm:w-24 xl:w-[12%]", cell: (r) => formatDuration(r.typical_ms) },
        { header: "Slowest 5%", className: "w-24 xl:w-[12%]", cell: (r) => formatDuration(r.slow_ms) },
        { header: "Recorded", className: "hidden w-24 sm:table-cell xl:w-[12%]", cell: (r) => formatCount(r.count) },
        {
          header: "Last seen",
          className: "hidden w-32 xl:table-cell xl:w-[14%]",
          cell: (r) => <Time iso={r.last_seen} relative />,
        },
      ]}
    />
  )
}

/** The parts that send their log lines: the error tracker's projects. */
const logParts = { server: "Server", console: "Console", relay: "Relays", edge: "Edges" }
const logLevels: Record<string, string> = { info: "Info", warn: "Warning", error: "Error", fatal: "Error" }

type LogLine = Data<"/v1/admin/sentry/logs">["items"][number]

/** What the programs wrote to their logs, the newest first. A line with a reference leads to the error of the same request. */
function Logs({ filter }: { filter: Record<string, string> }) {
  const list = useCursorList<Data<"/v1/admin/sentry/logs">>("/v1/admin/sentry/logs", filter, { refetchMs: 60_000 })
  return (
    <CursorTable
      what="the logs"
      list={list}
      rows={(d) => d.items}
      rowKey={(l: LogLine) => l.id}
      empty="No log lines."
      columns={[
        {
          header: "Text",
          second: "w-56",
          cell: (l) => (
            <div className="min-w-0">
              <Name onOpen={() => window.open(l.url, "_blank", "noopener,noreferrer")} title={l.text} />
              <p className="truncate text-xs text-muted-foreground">
                {l.support_reference && (
                  <RecordLink href={errorHref(l.support_reference)}>Error of this request</RecordLink>
                )}{" "}
                {Object.entries(l.fields)
                  .map(([name, value]) => `${name} ${value}`)
                  .join(", ")}
              </p>
            </div>
          ),
        },
        {
          header: "Part",
          className: "hidden w-24 sm:table-cell xl:w-[12%]",
          cell: (l) => logParts[l.project as keyof typeof logParts] ?? l.project,
        },
        { header: "Level", className: "w-20 sm:w-24 xl:w-[12%]", cell: (l) => logLevels[l.level] ?? l.level },
        { header: "Time", className: "w-34 sm:w-32 xl:w-[14%]", cell: (l) => <Time iso={l.at} relative /> },
      ]}
    />
  )
}
