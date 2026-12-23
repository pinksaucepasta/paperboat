"use client"

import { useParams } from "next/navigation"
import { Details } from "@/components/details"
import { ErrorBlock } from "@/components/error-block"
import { RecordLink, userHref } from "@/components/links"
import { Facts, Page, Panel, RecordHeader } from "@/components/page"
import { ActionMenu, copyAction } from "@/components/row-menu"
import { Time } from "@/components/time"
import { Button } from "@/components/ui/button"
import { Skeleton } from "@/components/ui/skeleton"
import { useApiQuery, type Data } from "@/lib/api"

const words = (code: string) => {
  const text = code.replaceAll(/[._]/g, " ")
  return text.charAt(0).toUpperCase() + text.slice(1)
}

/** One error, found by the reference the user quotes. */
export default function ErrorPage() {
  const { reference } = useParams<{ reference: string }>()
  const query = useApiQuery<Data<"/v1/admin/support/{reference}">>(["error", reference], `/v1/admin/support/${encodeURIComponent(reference)}`)
  const e = query.data
  const owners = Object.entries(e?.records_by_owner ?? {})
  const records = owners.flatMap(([owner, list]) => list.map((record) => ({ owner, record })))
  const latest = records[0]?.record
  const title = e && (latest ? words(latest.code) : "Nothing recorded")
  const people = owners.map(([owner]) => owner).filter(Boolean)
  const parent = people.length === 1 ? { href: `${userHref(people[0])}?tab=errors`, title: "Errors" } : { href: "/users", title: "Users" }
  return (
    <Page parent={parent} title={title}>
      {query.isError && !e ? (
        <ErrorBlock what="this error" error={query.error} retry={() => query.refetch()} />
      ) : (
        <>
          <RecordHeader
            title={title}
            facts={[
              reference,
              latest && <>Last seen <Time key="t" iso={latest.group_last_seen ?? latest.at} relative /></>,
              ...people.map((owner) => (
                <RecordLink key={owner} href={userHref(owner)}>
                  Open user
                </RecordLink>
              )),
            ]}
          >
            {e?.sentry_search_url && (
              <Button variant="outline" size="lg" nativeButton={false} render={<a href={e.sentry_search_url} target="_blank" rel="noopener noreferrer" />}>
                Open error report
              </Button>
            )}
            <ActionMenu label="More" actions={[copyAction("reference", reference)]} />
          </RecordHeader>
          {!e && <Skeleton className="h-40 w-full" />}
          {e && records.length === 0 && <p className="py-12 text-center text-sm text-muted-foreground">Nothing is recorded under this reference. Errors are kept for seven days.</p>}
          {records.map(({ record: r }) => (
            <Panel key={r.id} title={`${words(r.operation)}, in ${r.component}`}>
              <Facts
                rows={[
                  ["When", <Time key="t" iso={r.at} />],
                  ["What failed", words(r.stage)],
                  ["Why", words(r.cause)],
                  ["Version", r.release],
                  Boolean(r.group_occurrences) && ["Seen", `${r.group_occurrences} ${r.group_occurrences === 1 ? "time" : "times"}`],
                ]}
              />
              <Details
                rows={[
                  ["Code", r.code],
                  ["Outcome", words(r.outcome)],
                  Boolean(r.http_status) && ["Answer", r.http_status],
                  Boolean(r.request_id) && ["Request", r.request_id],
                  Boolean(r.sentry_event_id) && ["Report", r.sentry_event_id],
                ]}
              />
            </Panel>
          ))}
        </>
      )}
    </Page>
  )
}
