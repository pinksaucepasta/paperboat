"use client"

import Link from "next/link"
import { CopyButton, CopyText, copyShown } from "@/components/copy-button"
import { useParams } from "next/navigation"
import { errorActions, errorColumns, errorWords } from "@/components/customers/errors"
import { MachinesList } from "@/components/customers/machines"
import { Table } from "@/components/data-table"
import { Details } from "@/components/details"
import { ErrorBlock } from "@/components/error-block"
import { RecordLink, userHref } from "@/components/links"
import { Copied, Facts, Page, Panel, RecordHeader } from "@/components/page"
import { ActionMenu, copyAction } from "@/components/row-menu"
import { Time } from "@/components/time"
import { Button } from "@/components/button"
import { Skeleton } from "@/components/ui/skeleton"
import { useApiQuery, type Data, type Schemas } from "@/lib/api"
import { count } from "@/lib/format"
import { ArrowSquareOutIcon } from "@phosphor-icons/react"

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
              latest && (
                <>
                  Last seen <Time key="t" iso={latest.group_last_seen ?? latest.at} relative />
                </>
              ),
              latest?.release,
            ]}
          >
            {e?.sentry_search_url && (
              <Button
                variant="outline"
                size="lg"
                nativeButton={false}
                render={<a href={e.sentry_search_url} target="_blank" rel="noopener noreferrer" />}
              >
                <ArrowSquareOutIcon data-icon="inline-start" />
                Open error report
              </Button>
            )}
            <ActionMenu label="More" actions={[copyAction("reference", reference)]} />
          </RecordHeader>
          {!e && <Skeleton className="h-40 w-full" />}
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

const unsent = { disabled: "Not sent, reports are off", filtered: "Not sent, it is a known kind", unconfirmed: "Sent" }

function Occurrence({ record: r, report }: { record: Record; report?: string }) {
  const seen = r.group_occurrences ?? 0
  return (
    <Panel title={`${errorWords(r.operation)}, in ${r.component}`}>
      <Facts
        rows={[
          ["When", <Time key="t" iso={r.at} />],
          ["What failed", errorWords(r.stage)],
          ["Why", r.cause === "none" ? "Not known" : errorWords(r.cause)],
          ["Version", r.release],
          seen > 0 && [
            "Seen",
            <span key="s">
              {count(seen, "time", "times")}
              {seen > 1 && r.group_first_seen && (
                <>
                  , first <Time iso={r.group_first_seen} relative />
                </>
              )}
            </span>,
          ],
          Boolean(r.request_id) && [
            "Request",
            <span key="r" className="flex min-w-0 items-center gap-1">
              <span className="truncate" title={r.request_id}>
                <RecordLink href={`/errors?q=${encodeURIComponent(r.request_id ?? "")}`}>{r.request_id}</RecordLink>
              </span>
              <CopyButton value={r.request_id ?? ""} label="Copy request ID" className="-my-1.5 shrink-0" />
            </span>,
          ],
          Boolean(r.error_chain?.length) && [
            "Error",
            <ul key="e" className="py-2 font-mono text-code">
              {r.error_chain?.map((line, i) => (
                <li key={i}>{line}</li>
              ))}
            </ul>,
          ],
          Boolean(r.source_file) && [
            "Source",
            <span key="f" className="font-mono text-code">
              {[`${r.source_file}${r.source_line ? `:${r.source_line}` : ""}`, r.source_function]
                .filter(Boolean)
                .join(" ")}
            </span>,
          ],
        ]}
      />
      <Details
        rows={[
          ["Code", r.code],
          ["Outcome", errorWords(r.outcome)],
          ["Severity", errorWords(r.severity)],
          Boolean(r.error_type) && ["Error type", r.error_type],
          Boolean(r.http_status) && ["Answer", r.http_status],
          Boolean(r.errno) && ["System error", r.errno],
          Boolean(r.correlation_id) && ["Operation", <Copied key="o" value={r.correlation_id ?? ""} />],
          [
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
