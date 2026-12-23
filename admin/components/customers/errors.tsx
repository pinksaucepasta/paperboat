"use client"

import { DataTable, Name } from "@/components/data-table"
import { errorHref } from "@/components/links"
import { copyAction } from "@/components/row-menu"
import { Time } from "@/components/time"
import type { Data } from "@/lib/api"
import { useCursorList } from "@/lib/paging"

const words = (code: string) => {
  const text = code.replaceAll(/[._]/g, " ")
  return text.charAt(0).toUpperCase() + text.slice(1)
}

/** The errors a user was shown, with the reference they can quote. Kept for seven days. */
export function ErrorsList({ account }: { account: string }) {
  const list = useCursorList<Data<"/v1/admin/support">>("/v1/admin/support", { account })
  return (
    <DataTable
      what="the errors"
      list={list}
      rows={(d) => d.references}
      rowKey={(r) => r.support_reference}
      empty="No errors in the last seven days."
      actions={(r) => [copyAction("reference", r.support_reference)]}
      columns={[
        { header: "Error", cell: (r) => <Name href={errorHref(r.support_reference)} title={words(r.code)} below={`${words(r.operation)}, in ${r.component}`} /> },
        { header: "Version", className: "hidden w-40 md:table-cell", cell: (r) => r.release },
        { header: "Times", className: "hidden w-20 sm:table-cell", cell: (r) => r.reports },
        { header: "Last seen", className: "w-36", cell: (r) => <Time iso={r.last_seen} relative /> },
      ]}
    />
  )
}
