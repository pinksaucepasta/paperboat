"use client"

import { DownloadSimpleIcon } from "@phosphor-icons/react"
import { CursorTable } from "@/components/cursor-table"
import { Name } from "@/components/data-table"
import { errorToast } from "@/components/error-reference"
import { errorHref, Owner } from "@/components/links"
import { Time } from "@/components/time"
import { api, type Data, type Schemas } from "@/lib/api"
import { formatBytes } from "@/lib/format"
import { useCursorList } from "@/lib/paging"

type Report = Schemas["OperatorBugReport"]

async function download(reference: string) {
  try {
    const { url } = await api<Data<"/v1/admin/support/{reference}/bundle">>(
      `/v1/admin/support/${encodeURIComponent(reference)}/bundle`,
    )
    // The storage answers with an attachment, so the page stays.
    window.location.assign(url)
  } catch (error) {
    errorToast("Couldn’t download it", error)
  }
}

/** The bundles people sent with `pb bugreport`, the app or the menu bar: one user's, or everyone's. Kept for 14 days. */
export function BugReportsList({ account = "" }: { account?: string }) {
  const list = useCursorList<Data<"/v1/admin/bug-reports">>("/v1/admin/bug-reports", { account }, { refetchMs: 60_000 })
  return (
    <CursorTable
      what="the bug reports"
      list={list}
      rows={(d) => d.items}
      rowKey={(r: Report) => r.support_reference}
      empty="No bug reports."
      actions={(r) => [
        {
          key: "download",
          label: "Download",
          icon: DownloadSimpleIcon,
          onSelect: () => void download(r.support_reference),
        },
      ]}
      columns={[
        !account && { header: "User", cell: (r) => <Owner person={r.owner} /> },
        {
          header: "From",
          cell: (r) => (
            <Name
              href={errorHref(r.support_reference)}
              title={[r.app ? "The app" : "pb", r.computer].filter(Boolean).join(" on ")}
            />
          ),
        },
        { header: "Sent", className: "hidden w-36 sm:table-cell", cell: (r) => <Time iso={r.sent_at} relative /> },
        { header: "Size", className: "hidden w-24 sm:table-cell", cell: (r) => formatBytes(r.bytes) },
      ]}
    />
  )
}
