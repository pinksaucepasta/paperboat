"use client"

import { useRouter } from "next/navigation"
import { ErrorsList } from "@/components/customers/errors"
import { CursorTable } from "@/components/cursor-table"
import { Name } from "@/components/data-table"
import { ListToolbar } from "@/components/list-toolbar"
import { errorHref, trackerHref } from "@/components/links"
import { Page, Tabbed } from "@/components/page"
import { Time } from "@/components/time"
import { useFeature, type Data } from "@/lib/api"
import { useCursorList } from "@/lib/paging"
import { capital, formatCount } from "@/lib/format"
import { referenceIn, requestIn } from "@/lib/error-search"
import { useTab, useUrlParam, useUrlSearch } from "@/lib/url-state"

/** Every error people were shown, found by what they quote, and every failure the error tracker has, where one is connected. */
export default function ErrorsPage() {
  const router = useRouter()
  const tracker = useFeature("error_tracker")
  const [typed, setTyped, asked] = useUrlSearch("q")
  const [tab, setTab] = useTab(tracker ? (["shown", "tracker"] as const) : (["shown"] as const))
  const [show, setShow] = useUrlParam("show", "failures")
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
      <ErrorsList q={request} failures={!request && show === "failures"} />
    )
  return (
    <Page title="Errors">
      <ListToolbar
        search={{ value: typed, onChange: search, placeholder: "Paste a reference (support_…, request_…)" }}
        filters={
          asked || tab === "tracker"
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
      {tracker && !asked ? (
        <Tabbed
          label="Errors"
          value={tab}
          onChange={setTab}
          tabs={[
            { id: "shown", title: "Shown to people" },
            { id: "tracker", title: "All failures" },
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

/** The issues of the error tracker, also those no user was shown. */
function TrackerIssues() {
  const router = useRouter()
  const list = useCursorList<Data<"/v1/admin/sentry/issues">>(
    "/v1/admin/sentry/issues",
    {},
    { cursor: "cursor", refetchMs: 60_000 },
  )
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
