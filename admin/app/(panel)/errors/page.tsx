"use client"

import { useRouter } from "next/navigation"
import { ErrorsList } from "@/components/customers/errors"
import { CursorTable } from "@/components/cursor-table"
import { Name } from "@/components/data-table"
import { ListToolbar } from "@/components/list-toolbar"
import { NotOnThisServer } from "@/components/not-on-this-server"
import { errorHref } from "@/components/links"
import { Page, Tabbed } from "@/components/page"
import { Time } from "@/components/time"
import { useFeature, type Data } from "@/lib/api"
import { useCursorList } from "@/lib/paging"
import { formatCount } from "@/lib/format"
import { referenceIn, requestIn } from "@/lib/error-search"
import { useTab, useUrlSearch } from "@/lib/url-state"

/** Every error users were shown, found by what they quote, and what the error tracker has collected. */
export default function ErrorsPage() {
  const router = useRouter()
  const tracker = useFeature("error_tracker")
  const [typed, setTyped, asked] = useUrlSearch("q")
  const [tab, setTab] = useTab(tracker ? (["shown", "tracker"] as const) : (["shown"] as const))
  const request = requestIn(asked)
  const search = (text: string) => {
    const reference = referenceIn(text)
    if (reference) router.push(errorHref(reference))
    else setTyped(text)
  }
  const list =
    asked && !request ? (
      <p className="py-12 text-center text-sm text-muted-foreground">
        Not a reference. It starts with support_ or request_ and is best pasted whole.
      </p>
    ) : (
      <ErrorsList q={request} />
    )
  // Without a tracker only a request's errors are listed: an error's own page links here with its request id.
  if (!tracker && !asked)
    return (
      <Page title="Errors">
        <NotOnThisServer href="/overview" home="Overview" />
      </Page>
    )
  return (
    <Page title="Errors">
      <ListToolbar
        search={{ value: typed, onChange: search, placeholder: "Paste a reference (support_…, request_…)" }}
      />
      {tracker && !asked ? (
        <Tabbed
          label="Errors"
          value={tab}
          onChange={setTab}
          tabs={[
            { id: "shown", title: "Shown to users" },
            { id: "tracker", title: "Error tracker" },
          ]}
        >
          {tab === "tracker" ? <TrackerIssues /> : list}
        </Tabbed>
      ) : (
        list
      )}
    </Page>
  )
}

type Issue = Data<"/v1/admin/sentry/issues">["issues"][number]
const word = (text = "") => text.charAt(0).toUpperCase() + text.slice(1)

/** The issues of the error tracker, also those no user was shown. What an error said stays there. */
function TrackerIssues() {
  const list = useCursorList<Data<"/v1/admin/sentry/issues">>("/v1/admin/sentry/issues", {}, { cursor: "cursor" })
  return (
    <CursorTable
      what="the error tracker’s issues"
      list={list}
      rows={(d) => d.issues}
      rowKey={(i: Issue) => `${i.project}/${i.id}`}
      empty="No errors."
      columns={[
        {
          header: "Issue",
          cell: (i) => <Name onOpen={() => void window.open(i.url, "_blank", "noopener")} title={i.short_id || i.id} />,
        },
        { header: "Project", className: "hidden w-40 md:table-cell", cell: (i) => i.project },
        { header: "Level", className: "hidden w-28 md:table-cell", cell: (i) => word(i.level) || "Unknown" },
        { header: "State", className: "hidden w-32 sm:table-cell", cell: (i) => word(i.status) },
        { header: "Times", className: "w-20 sm:w-24", cell: (i) => formatCount(i.count) },
        {
          header: "First seen",
          className: "hidden w-36 lg:table-cell",
          cell: (i) => <Time iso={i.first_seen} relative />,
        },
        {
          header: "Last seen",
          className: "hidden w-36 sm:table-cell",
          cell: (i) => <Time iso={i.last_seen} relative />,
        },
      ]}
    />
  )
}
