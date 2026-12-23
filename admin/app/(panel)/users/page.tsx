"use client"

import { useMemo } from "react"
import { BanState } from "@/components/ban-state"
import { DataTable } from "@/components/data-table"
import { RecordLink, userHref } from "@/components/links"
import { ListToolbar } from "@/components/list-toolbar"
import { Page } from "@/components/page"
import { Time } from "@/components/time"
import { Mono } from "@/components/values"
import type { Data } from "@/lib/api"
import { useCursorList } from "@/lib/paging"
import { useUrlParam, useUrlSearch } from "@/lib/url-state"

type Accounts = Data<"/v1/admin/accounts">

export default function UsersPage() {
  const [typed, setQ, q] = useUrlSearch("q")
  const [status, setStatus] = useUrlParam("status")
  const filters = useMemo(() => ({ q, status }), [q, status])
  const list = useCursorList<Accounts>("/v1/admin/accounts", filters)
  return (
    <Page title="Users">
      <div className="flex flex-col gap-3">
        <ListToolbar
          search={{ placeholder: "Email, name or id", value: typed, onChange: setQ }}
          filters={[{ key: "status", label: "Status", value: status, onChange: (v) => setStatus(v ?? ""), options: { active: "Active", suspended: "Banned" } }]}
        />
        <DataTable
          what="users"
          list={list}
          rows={(d) => d.accounts}
          rowKey={(a) => a.id}
          rowHref={(a) => userHref(a.id)}
          empty="No users match."
          columns={[
            { header: "Email", cell: (a) => <RecordLink href={userHref(a.id)}>{a.primary_email}</RecordLink> },
            { header: "Name", className: "hidden max-w-56 md:table-cell", cell: (a) => a.display_name },
            { header: "Status", cell: (a) => <BanState banned={a.status === "suspended"} state={a.status} reason={a.ban_reason} /> },
            { header: "ID", className: "hidden lg:table-cell", cell: (a) => <Mono>{a.id}</Mono> },
            { header: "Joined", className: "hidden md:table-cell", cell: (a) => <Time iso={a.created_at} relative /> },
          ]}
        />
      </div>
    </Page>
  )
}
