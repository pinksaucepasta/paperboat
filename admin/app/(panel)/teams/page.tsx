"use client"

import { useMemo } from "react"
import { BanState } from "@/components/ban-state"
import { DataTable } from "@/components/data-table"
import { RecordLink, teamHref, userHref } from "@/components/links"
import { ListToolbar } from "@/components/list-toolbar"
import { Page } from "@/components/page"
import { StatusBadge } from "@/components/values"
import type { Data } from "@/lib/api"
import { useCursorList } from "@/lib/paging"
import { useUrlParam, useUrlSearch } from "@/lib/url-state"

export default function TeamsPage() {
  const [typed, setQ, q] = useUrlSearch("q")
  const [suspended, setSuspended] = useUrlParam("suspended")
  const filters = useMemo(() => ({ q, suspended }), [q, suspended])
  const list = useCursorList<Data<"/v1/admin/teams">>("/v1/admin/teams", filters)
  return (
    <Page title="Teams">
      <div className="flex flex-col gap-3">
        <ListToolbar
          search={{ placeholder: "Team or owner id", value: typed, onChange: setQ }}
          filters={[{ key: "ban", label: "Ban", value: suspended, onChange: (v) => setSuspended(v ?? ""), options: { false: "Not banned", true: "Banned" } }]}
        />
        <DataTable
          what="teams"
          list={list}
          rows={(d) => d.teams}
          rowKey={(t) => t.id}
          rowHref={(t) => teamHref(t.id)}
          empty="No teams match."
          columns={[
            { header: "Team", cell: (t) => <RecordLink mono href={teamHref(t.id)}>{t.id}</RecordLink> },
            { header: "Owner", className: "hidden md:table-cell", cell: (t) => <RecordLink mono href={userHref(t.owner_account)}>{t.owner_account}</RecordLink> },
            { header: "Status", cell: (t) => <BanState banned={t.suspended} state="active" reason={t.ban_reason} /> },
            { header: "Billing", className: "hidden md:table-cell", cell: (t) => (t.billing_state ? <StatusBadge state={t.billing_state} /> : "—") },
          ]}
        />
      </div>
    </Page>
  )
}
