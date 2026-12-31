"use client"

import { CursorTable } from "@/components/cursor-table"
import { Name, type Column } from "@/components/data-table"
import { errorHref, Owner } from "@/components/links"
import { copyAction } from "@/components/row-menu"
import { Time } from "@/components/time"
import type { Data, Schemas } from "@/lib/api"
import { formatCount } from "@/lib/format"
import { useCursorList } from "@/lib/paging"

type Shown = Schemas["OperatorSupportReference"]

export const errorWords = (code: string) => {
  const text = code.replaceAll(/[._]/g, " ").replace(/^http\b/, "HTTP")
  return text.charAt(0).toUpperCase() + text.slice(1)
}

const programs: Record<string, string> = {
  "paperboat-server": "the server",
  "paperboat-cli": "pb",
  "paperboat-daemon": "pb’s background service",
  "paperboat-mobile": "the app",
}

/** What was being done, and in which program. */
export const errorWhile = (r: { operation: string; component: string }) =>
  `${errorWords(r.operation)}, in ${programs[r.component] ?? r.component}`

/** Who was shown an error: a person, several people, or nobody signed in. */
export const errorWho = (r: Shown) =>
  r.people && r.people > 1 ? (
    `${formatCount(r.people)} people`
  ) : r.owner.id ? (
    <Owner person={r.owner} />
  ) : (
    "Nobody signed in"
  )

/** The columns of a list of errors; `owned` leaves out who was shown them, on their own page. */
export const errorColumns = (owned?: boolean): Column<Shown>[] => [
  { header: "Error", cell: (r) => <Name href={errorHref(r.support_reference)} title={errorWords(r.code)} /> },
  {
    header: "While",
    className: "hidden w-52 xl:table-cell",
    cell: errorWhile,
  },
  ...(owned
    ? []
    : [
        {
          header: "User",
          className: "hidden w-40 md:table-cell",
          cell: errorWho,
        },
      ]),
  { header: "Version", className: "hidden w-32 lg:table-cell", cell: (r) => r.release },
  { header: "Times", className: "hidden w-20 sm:table-cell sm:w-24 xl:w-[10%]", cell: (r) => formatCount(r.reports) },
  { header: "Last seen", className: "hidden w-36 sm:table-cell", cell: (r) => <Time iso={r.last_seen} relative /> },
]

export const errorActions = (r: Shown) => [copyAction("reference", r.support_reference)]

/** The errors users were shown, with the reference they can quote: one user's, or everyone's. Kept for seven days. */
export function ErrorsList({
  account = "",
  q = "",
  failures,
}: {
  account?: string
  q?: string
  /** Leave out what was refused as it should be: a missing sign-in, a wrong address. */
  failures?: boolean
}) {
  const list = useCursorList<Data<"/v1/admin/support">>(
    "/v1/admin/support",
    {
      account,
      q,
      failures: failures ? "1" : "",
    },
    { refetchMs: 60_000 },
  )
  return (
    <CursorTable
      what="the errors"
      list={list}
      rows={(d) => d.items}
      rowKey={(r) => `${r.component}/${r.operation}/${r.code}/${r.support_reference}`}
      empty={
        q
          ? "Nothing is recorded under it. Errors are kept for seven days."
          : failures
            ? "Nothing failed in the last seven days."
            : "No errors in the last seven days."
      }
      actions={errorActions}
      columns={errorColumns(Boolean(account))}
    />
  )
}
