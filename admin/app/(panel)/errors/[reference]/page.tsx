"use client"

import { DownloadSimpleIcon } from "@phosphor-icons/react"
import { useMutation } from "@tanstack/react-query"
import Link from "next/link"
import { useState } from "react"
import { CopyButton, CopyText, copyShown } from "@/components/copy-button"
import { useParams } from "next/navigation"
import { errorActions, errorWhile, errorWho, errorWords } from "@/components/customers/errors"
import { MachinesList } from "@/components/customers/machines"
import { Name, Table } from "@/components/data-table"
import { ErrorBlock } from "@/components/error-block"
import { ErrorMessage } from "@/components/error-reference"
import { errorHref, RecordLink, userHref } from "@/components/links"
import { ListPager } from "@/components/list-pager"
import { Copied, Facts, FactSkeleton, Page, Panel, RecordHeader } from "@/components/page"
import { ActionMenu, copyAction } from "@/components/row-menu"
import { Time } from "@/components/time"
import { Button } from "@/components/button"
import {
  ErrorLoading,
  ErrorView,
  ShownTo,
  ShownToLoading,
  tagRows,
  TrackerLink,
  type TrackerDetail,
} from "@/components/error-view"
import { useCount } from "@/lib/last-count"
import { api, useApiQuery, useFeature, type Data } from "@/lib/api"
import { count, formatBytes } from "@/lib/format"
import { sourceFrames } from "@/lib/tracker"

type Lookup = Data<"/v1/admin/support/{reference}">
type Record = Lookup["records_by_owner"][string][number]

/** One error, found by the reference the user quotes: who, when, what failed and why, and what else happened then. */
export default function ErrorPage() {
  const { reference } = useParams<{ reference: string }>()
  const path = `/v1/admin/support/${encodeURIComponent(reference)}`
  const query = useApiQuery<Lookup>(["error", reference], path)
  const tracker = useFeature("error_tracker")
  const e = query.data
  const records = Object.values(e?.records_by_owner ?? {}).flat()
  const latest = records.at(-1)
  const people = [...new Set([...records.map((r) => r.owner_id), e?.owner_id])].filter((id): id is string =>
    Boolean(id),
  )
  const shown = useCount("people", e && (latest ? people.length : 0), 1)
  const who = useCount("who", e && people.length, 1)
  const tracked = useCount("tracked", e && Number(Boolean(e.sentry_search_url)), 1)
  const bundle = useCount("bundle", e && Number(Boolean(e.diagnostic_bundle)))
  const failures = useCount("records", e && records.length, 1)
  // Named by the failure: the last record of a failure that ended says only that it recovered.
  const failure = records.findLast((r) => r.outcome !== "success") ?? latest
  const title =
    e && (failure ? errorWords(failure.code) : e.diagnostic_bundle ? "Diagnostic bundle" : "Nothing recorded")
  return (
    <Page parent={{ href: "/errors", title: "Errors" }} title={title}>
      {query.isError && !e ? (
        <ErrorBlock what="this error" error={query.error} retry={() => query.refetch()} />
      ) : (
        <>
          <RecordHeader
            title={title}
            known
            facts={[
              <CopyText
                key="ref"
                value={reference}
                title={reference}
                className={`max-w-[calc(100%-1.25rem)] ${copyShown}`}
              />,
              ...(latest ? people.map((id) => <ShownTo key={id} id={id} />) : []),
              ...(e
                ? []
                : Array.from({ length: shown }, (_, n) => (
                    <span key={n}>
                      Shown to <ShownToLoading />
                    </span>
                  ))),
            ]}
          >
            {tracked > 0 && <TrackerLink href={e?.sentry_search_url} />}
            {tracker && (
              <Button
                variant="outline"
                nativeButton={false}
                render={<Link href={`/errors?tab=logs&q=${encodeURIComponent(reference)}`} />}
              >
                Log lines
              </Button>
            )}
            <ActionMenu label="More" actions={[copyAction("reference", reference)]} />
          </RecordHeader>
          {e && records.length === 0 && !e.diagnostic_bundle && (
            <p className="py-12 text-center text-sm text-muted-foreground">
              Nothing is recorded under this reference. Errors are kept for seven days, diagnostic bundles for 14.
            </p>
          )}
          {bundle > 0 && <Bundle reference={reference} bundle={e?.diagnostic_bundle ?? undefined} />}
          {!e && failures > 0 && <ErrorLoading labels={["When", "Seen", "First seen", "Version"]} />}
          {records.map((r, n) => (
            <Occurrence
              key={r.id}
              main={n === 0}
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
          {(e ? people : Array.from({ length: who }, () => undefined)).map((id, n) => (
            <Who key={id ?? n} id={id} />
          ))}
          <Related key={reference} reference={reference} />
        </>
      )}
    </Page>
  )
}

/** What they sent with `pb bugreport`, or from the app or the menu bar. */
function Bundle({
  reference,
  bundle: b,
}: {
  reference: string
  /** Undefined while the error loads. */
  bundle?: NonNullable<Lookup["diagnostic_bundle"]>
}) {
  const download = useMutation({
    mutationFn: () =>
      api<Data<"/v1/admin/support/{reference}/bundle">>(`/v1/admin/support/${encodeURIComponent(reference)}/bundle`),
    // The storage answers with an attachment, so the page stays.
    onSuccess: ({ url }) => window.location.assign(url),
  })
  const unfinished = b?.state === "unfinished"
  return (
    <Panel
      title="Diagnostic bundle"
      action={
        !unfinished && (
          <Button size="lg" variant="outline" disabled={!b || download.isPending} onClick={() => download.mutate()}>
            <DownloadSimpleIcon data-icon="inline-start" />
            Download
          </Button>
        )
      }
    >
      {unfinished && (
        <p className="text-sm text-muted-foreground">
          The upload was started but has not finished, so there is nothing to download. If it stays like this, ask them
          to send the report again.
        </p>
      )}
      {download.isError && (
        <div role="alert" className="text-sm text-destructive">
          <ErrorMessage error={download.error} />
        </div>
      )}
      <Facts
        rows={[
          [unfinished ? "Started" : "Sent", b ? <Time key="s" iso={b.sent_at} /> : <FactSkeleton key="s" />],
          ["Size", b ? formatBytes(b.bytes) : <FactSkeleton key="b" className="w-16" />],
          !unfinished && ["Kept until", b ? <Time key="k" iso={b.kept_until} /> : <FactSkeleton key="k" />],
        ]}
      />
    </Panel>
  )
}

const unsent = { disabled: "", filtered: "Not sent", unconfirmed: "Sent" }

/** The tags of the tracker's event that the record itself says. */
const recorded = new Set([
  ...["component", "operation", "stage", "name", "cause", "code", "error_type", "error_chain", "error_message"],
  ...["errno", "http_status", "source_file", "source_function", "source_line"],
  ...["outcome", "severity", "correlation_id", "support_reference"],
])

/** One record of ours; what the error tracker has of it joins when it answers, and the page never waits for that. */
function Occurrence({ record: r, report, main }: { record: Record; report?: string; main: boolean }) {
  const tracker = useFeature("error_tracker")
  const event = tracker ? r.sentry_event_id : undefined
  const query = useApiQuery<TrackerDetail>(
    ["tracker-event", event],
    event ? `/v1/admin/sentry/events/${encodeURIComponent(event)}` : null,
  )
  const d = query.data
  const seen = r.group_occurrences ?? 0
  return (
    <Panel title={errorWhile(r)}>
      <ErrorView
        main={main}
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
function Who({ id }: { /** Undefined while the error loads. */ id?: string }) {
  const user = useApiQuery<Data<"/v1/admin/accounts/{account_id}">>(
    ["account", id],
    id ? `/v1/admin/accounts/${encodeURIComponent(id)}` : null,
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
                href={userHref(u.id)}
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
        <Facts rows={["Name", "Email"].map((label) => [label, <FactSkeleton key={label} />])} />
      )}
      <MachinesList filters={id ? { account: id } : null} owned empty="No machines of their own." />
    </Panel>
  )
}

const relatedPageSize = 20

function Related({ reference }: { reference: string }) {
  const [cursors, setCursors] = useState<string[]>([])
  const page = cursors.length + 1
  const params = new URLSearchParams({ related: reference, limit: String(relatedPageSize) })
  if (page > 1) params.set("cursor", cursors[page - 2])
  const query = useApiQuery<Data<"/v1/admin/support">>(
    ["errors", "related", reference, params.toString()],
    `/v1/admin/support?${params}`,
  )
  if (query.isError && !query.data)
    return <ErrorBlock what="the related errors" error={query.error} retry={() => query.refetch()} />
  const data = query.data
  const next = data?.next_cursor
  return (
    <Panel
      title="Related errors"
      info="Other occurrences of the same error, request or operation, and what the same user was shown within ten minutes."
    >
      <Table
        items={data?.items}
        placeholders={2}
        rowKey={(r) => r.support_reference}
        empty="Nothing else went wrong."
        columns={[
          { header: "Error", cell: (r) => <Name href={errorHref(r.support_reference)} title={errorWords(r.code)} /> },
          {
            header: "Reference",
            className: "hidden w-52 lg:table-cell xl:w-96",
            cell: (r) => (
              <span className="block truncate font-mono text-code" title={r.support_reference}>
                {r.support_reference}
              </span>
            ),
          },
          { header: "User", className: "hidden w-40 md:table-cell", cell: errorWho },
          {
            header: "Last seen",
            className: "hidden w-36 sm:table-cell",
            cell: (r) => <Time iso={r.last_seen} relative />,
          },
        ]}
        actions={errorActions}
      />
      {data && (
        <ListPager
          page={page}
          size={relatedPageSize}
          count={data.items.length}
          total={data.total}
          capped={data.total_capped}
          more={Boolean(next)}
          go={(to) => setCursors(to > page && next ? [...cursors, next] : cursors.slice(0, to - 1))}
        />
      )}
    </Panel>
  )
}
