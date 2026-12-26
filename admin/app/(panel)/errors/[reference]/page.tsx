"use client"

import Link from "next/link"
import { CopyButton, CopyText, copyShown } from "@/components/copy-button"
import { useParams } from "next/navigation"
import { errorActions, errorColumns, errorWords } from "@/components/customers/errors"
import { MachinesList } from "@/components/customers/machines"
import { Table } from "@/components/data-table"
import { ErrorBlock } from "@/components/error-block"
import { RecordLink, userHref } from "@/components/links"
import { Copied, Facts, Page, Panel, RecordHeader } from "@/components/page"
import { ActionMenu, copyAction } from "@/components/row-menu"
import { Time } from "@/components/time"
import { ErrorLoading, ErrorView, ShownTo, tagRows, TrackerLink, type TrackerDetail } from "@/components/error-view"
import { Skeleton } from "@/components/ui/skeleton"
import { useApiQuery, useFeature, type Data, type Schemas } from "@/lib/api"
import { count } from "@/lib/format"
import { sourceFrames } from "@/lib/tracker"

type Lookup = Data<"/v1/admin/support/{reference}">
type Record = Lookup["records_by_owner"][string][number]

/** One error, found by the reference the user quotes: who, when, what failed and why, and what else happened then. */
export default function ErrorPage() {
  const { reference } = useParams<{ reference: string }>()
  const path = `/v1/admin/support/${encodeURIComponent(reference)}`
  const query = useApiQuery<Lookup>(["error", reference], path)
  const e = query.data
  const records = Object.values(e?.records_by_owner ?? {}).flat()
  const latest = records.at(-1)
  const people = [...new Set([...records.map((r) => r.owner_id), e?.owner_id])].filter((id): id is string =>
    Boolean(id),
  )
  const title =
    e && (latest ? errorWords(latest.code) : e.diagnostic_bundle_uploaded ? "Diagnostic bundle" : "Nothing recorded")
  return (
    <Page parent={{ href: "/errors", title: "Errors" }} title={title}>
      {query.isError && !e ? (
        <ErrorBlock what="this error" error={query.error} retry={() => query.refetch()} />
      ) : (
        <>
          <RecordHeader
            title={title}
            facts={[
              <CopyText
                key="ref"
                value={reference}
                title={reference}
                className={`max-w-[calc(100%-1.25rem)] ${copyShown}`}
              />,
              ...(latest ? people.map((id) => <ShownTo key={id} id={id} />) : []),
            ]}
          >
            {e?.sentry_search_url && <TrackerLink href={e.sentry_search_url} />}
            <ActionMenu label="More" actions={[copyAction("reference", reference)]} />
          </RecordHeader>
          {!e && <ErrorLoading labels={["When", "Seen", "First seen", "Version"]} />}
          {e && records.length === 0 && !e.diagnostic_bundle_uploaded && (
            <p className="py-12 text-center text-sm text-muted-foreground">
              Nothing is recorded under this reference. Errors are kept for seven days.
            </p>
          )}
          {e?.diagnostic_bundle_uploaded && (
            <p className="text-sm text-muted-foreground">They sent a diagnostic bundle with this reference.</p>
          )}
          {records.map((r) => (
            <Occurrence
              key={r.id}
              record={r}
              report={r.sentry_event_id ? e?.sentry_links[r.sentry_event_id] : undefined}
            />
          ))}
          {e?.truncated && <p className="text-sm text-muted-foreground">Only the first {records.length} are shown.</p>}
          {e && e.dropped_records > 0 && (
            <p className="text-sm text-muted-foreground">
              The server had to drop {count(e.dropped_records, "record", "records")} since it started, so something may
              be missing here.
            </p>
          )}
          {people.map((id) => (
            <Who key={id} id={id} />
          ))}
          {e && <Related reference={reference} />}
        </>
      )}
    </Page>
  )
}

const unsent = { disabled: "", filtered: "Not sent, it is a known kind", unconfirmed: "Sent" }

/** The tags of the tracker's event that the record itself says. */
const recorded = new Set([
  ...["component", "operation", "stage", "name", "cause", "code", "error_type", "error_chain", "error_message"],
  ...["errno", "http_status", "source_file", "source_function", "source_line"],
  ...["outcome", "severity", "correlation_id", "support_reference"],
])

/** One record of ours; what the error tracker has of it joins when it answers, and the page never waits for that. */
function Occurrence({ record: r, report }: { record: Record; report?: string }) {
  const tracker = useFeature("error_tracker")
  const event = tracker ? r.sentry_event_id : undefined
  const query = useApiQuery<TrackerDetail>(
    ["tracker-event", event],
    event ? `/v1/admin/sentry/events/${encodeURIComponent(event)}` : null,
  )
  const d = query.data
  const seen = r.group_occurrences ?? 0
  return (
    <Panel title={`${errorWords(r.operation)}, in ${r.component}`}>
      <ErrorView
        glance={[
          ["When", <Time key="t" iso={r.at} relative />],
          seen > 0 && ["Seen", count(seen, "time", "times")],
          seen > 1 &&
            Boolean(r.group_first_seen) && ["First seen", <Time key="f" iso={r.group_first_seen ?? r.at} relative />],
          Boolean(r.release) && ["Version", r.release],
          ["What failed", errorWords(r.stage)],
          r.cause !== "none" && ["Why", errorWords(r.cause)],
        ]}
        said={[d?.tags.error_message ?? "", ...(r.error_chain ?? [])].filter(Boolean)}
        frames={d?.frames.length ? d.frames : sourceFrames(r.source_file, r.source_line, r.source_function)}
        breadcrumbs={d?.breadcrumbs}
        pending={query.isLoading}
        problem={
          query.isError &&
          query.error.status !== 404 && (
            <ErrorBlock
              what="the error tracker’s details"
              error={query.error}
              retry={() => query.refetch()}
              // One line where it fits: the reference follows the sentence.
              className="flex-row flex-wrap justify-start gap-x-4 py-0 *:justify-start"
            />
          )
        }
        rare={[
          Boolean(r.request_id) && [
            "Request",
            <span key="r" className="flex min-w-0 items-center gap-1">
              <span className="truncate" title={r.request_id}>
                <RecordLink href={`/errors?q=${encodeURIComponent(r.request_id ?? "")}`}>{r.request_id}</RecordLink>
              </span>
              <CopyButton value={r.request_id ?? ""} label="Copy request ID" className="-my-1.5 shrink-0" />
            </span>,
          ],
          ["Code", r.code],
          ["Outcome", errorWords(r.outcome)],
          ["Severity", errorWords(r.severity)],
          Boolean(r.error_type) && ["Error type", r.error_type],
          Boolean(r.http_status) && ["Answer", r.http_status],
          Boolean(r.errno) && ["System error", r.errno],
          Boolean(r.correlation_id) && ["Operation", <Copied key="o" value={r.correlation_id ?? ""} />],
          Boolean(r.sentry_event_id || unsent[r.reporting]) && [
            "Report",
            r.sentry_event_id && report ? (
              <a
                key="l"
                href={report}
                target="_blank"
                rel="noopener noreferrer"
                className="rounded-sm underline-offset-4 outline-none hover:underline focus-visible:ring-2 focus-visible:ring-ring/30"
              >
                {r.sentry_event_id}
              </a>
            ) : (
              r.sentry_event_id || unsent[r.reporting]
            ),
          ],
          Boolean(d?.environment) && ["Environment", d?.environment],
          ...tagRows(d?.tags ?? {}, recorded),
        ]}
      />
    </Panel>
  )
}

/** Who was shown it, and their machines: an error does not say on which one it was. */
function Who({ id }: { id: string }) {
  const user = useApiQuery<Data<"/v1/admin/accounts/{account_id}">>(
    ["account", id],
    `/v1/admin/accounts/${encodeURIComponent(id)}`,
  )
  const u = user.data
  if (user.isError && !u) return <ErrorBlock what="this user" error={user.error} retry={() => user.refetch()} />
  return (
    <Panel title="User">
      {u ? (
        <Facts
          rows={[
            [
              "Name",
              <Link
                key="n"
                href={userHref(id)}
                className="rounded-sm font-medium underline-offset-4 outline-none hover:underline focus-visible:ring-2 focus-visible:ring-ring/30"
              >
                {u.display_name || u.primary_email || "Deleted user"}
              </Link>,
            ],
            ["Email", u.primary_email],
            u.status !== "active" && [
              "State",
              <span key="s" className="text-destructive">
                {u.status === "suspended" ? "Banned" : "Deleted"}
              </span>,
            ],
          ]}
        />
      ) : (
        <Skeleton className="h-20 w-full" />
      )}
      <MachinesList filters={{ account: id }} owned empty="No machines of their own." />
    </Panel>
  )
}

function Related({ reference }: { reference: string }) {
  const query = useApiQuery<Data<"/v1/admin/support">>(
    ["errors", "related", reference],
    `/v1/admin/support?related=${encodeURIComponent(reference)}&limit=20`,
  )
  if (query.isError && !query.data)
    return <ErrorBlock what="the related errors" error={query.error} retry={() => query.refetch()} />
  const references: Schemas["OperatorSupportReference"][] | undefined = query.data?.references
  return (
    <Panel
      title="Related errors"
      info="Errors of the same request or operation, and what the same user was shown within ten minutes."
    >
      <Table
        items={references}
        placeholders={2}
        rowKey={(r) => r.support_reference}
        empty="Nothing else went wrong."
        columns={errorColumns()}
        actions={errorActions}
      />
      {query.data && query.data.total > query.data.references.length && (
        <p className="text-sm text-muted-foreground">{query.data.total - query.data.references.length} more</p>
      )}
    </Panel>
  )
}
