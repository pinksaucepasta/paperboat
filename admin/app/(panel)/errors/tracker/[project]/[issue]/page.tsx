"use client"

import { useParams } from "next/navigation"
import { errorWords } from "@/components/customers/errors"
import { ErrorBlock } from "@/components/error-block"
import {
  ErrorLoading,
  ErrorView,
  ShownTo,
  tagRows,
  TrackerLink,
  useAccount,
  type TrackerDetail,
} from "@/components/error-view"
import { errorHref, RecordLink } from "@/components/links"
import { Page, Panel, RecordHeader } from "@/components/page"
import { Time } from "@/components/time"
import { useApiQuery, type Data } from "@/lib/api"
import { referenceIn } from "@/lib/error-search"
import { capital, count } from "@/lib/format"
import { sourceFrames, trackerSaid } from "@/lib/tracker"

/** The tags the page says elsewhere than among the technical details. */
const said = new Set([
  ...["component", "operation", "stage", "cause", "error_chain", "error_message"],
  ...["source_file", "source_function", "source_line", "support_reference", "correlation_id"],
])

/** One issue of the error tracker and what its latest event said, also when nobody was shown it. */
export default function TrackerIssuePage() {
  const { project, issue } = useParams<{ project: string; issue: string }>()
  const path = `/v1/admin/sentry/issues/${encodeURIComponent(project)}/${encodeURIComponent(issue)}`
  const query = useApiQuery<TrackerDetail>(["tracker-issue", project, issue], path)
  const d = query.data
  const title = d && (d.title || d.short_id || d.id)
  // A tracker's event may carry a reference nobody was given (background work): only one that is recorded is linked.
  const reference = referenceIn(d?.tags.support_reference ?? "")
  const lookup = useApiQuery<Data<"/v1/admin/support">>(
    ["errors", "of", reference],
    reference ? `/v1/admin/support?q=${encodeURIComponent(reference)}` : null,
  )
  const shown = lookup.data?.items[0]
  const person = useAccount(shown?.owner.id || undefined)
  const missing = query.error?.status === 404
  return (
    <Page
      parent={{ href: "/errors?tab=tracker", title: "Errors" }}
      // A crumb without a title loads; a failed read does not.
      title={missing ? "Not found" : (title ?? (query.isError ? "Not loaded" : undefined))}
    >
      {missing ? (
        <p className="py-12 text-center text-sm text-muted-foreground">The error tracker doesn’t have this one.</p>
      ) : query.isError && !d ? (
        <ErrorBlock what="this error" error={query.error} retry={() => query.refetch()} />
      ) : (
        <>
          <RecordHeader
            title={title}
            known={d !== undefined && !lookup.isLoading && !person.isLoading}
            facts={[
              d?.short_id,
              shown?.owner.id && <ShownTo key="who" id={shown.owner.id} />,
              shown && (
                <RecordLink key="ref" href={errorHref(shown.support_reference)}>
                  {shown.support_reference}
                </RecordLink>
              ),
            ]}
          >
            <TrackerLink href={d?.url} />
          </RecordHeader>
          {d ? <Failure d={d} /> : <ErrorLoading labels={["Seen", "First seen", "Last seen", "Version"]} />}
        </>
      )}
    </Page>
  )
}

function Failure({ d }: { d: TrackerDetail }) {
  const { operation, component, stage, cause, error_chain: chain } = d.tags
  return (
    <Panel title={operation && component ? `${errorWords(operation)}, in ${component}` : d.project}>
      <ErrorView
        main
        glance={[
          ["Seen", count(d.count, "time", "times")],
          ["First seen", <Time key="f" iso={d.first_seen} relative />],
          ["Last seen", <Time key="l" iso={d.last_seen} relative />],
          Boolean(d.release) && ["Version", d.release],
          Boolean(stage) && ["What failed", errorWords(stage ?? "")],
          Boolean(cause) && cause !== "none" && ["Why", errorWords(cause ?? "")],
        ]}
        said={[trackerSaid(d), ...(chain?.split(",") ?? [])].filter(Boolean)}
        frames={
          d.frames.length > 0 ? d.frames : sourceFrames(d.tags.source_file, d.tags.source_line, d.tags.source_function)
        }
        breadcrumbs={d.breadcrumbs}
        rare={[
          ["Project", d.project],
          Boolean(d.environment) && ["Environment", d.environment],
          Boolean(d.level) && ["Level", capital(d.level ?? "")],
          Boolean(d.status) && ["State", capital(d.status)],
          ...tagRows(d.tags, said),
        ]}
      />
    </Panel>
  )
}
