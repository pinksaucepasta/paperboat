"use client"

import { CursorTable } from "@/components/cursor-table"
import { Name } from "@/components/data-table"
import { userHref } from "@/components/links"
import { copyAction } from "@/components/row-menu"
import { Time } from "@/components/time"
import type { Data } from "@/lib/api"
import { useCursorList } from "@/lib/paging"

/** The people in a team. */
export function MembersList({ team }: { team: string }) {
  const list = useCursorList<Data<"/v1/admin/teams/{team_id}/members">>(
    `/v1/admin/teams/${encodeURIComponent(team)}/members`,
    {},
    { refetchMs: 60_000 },
  )
  return (
    <CursorTable
      what="the members"
      list={list}
      rows={(d) => d.members}
      rowKey={(m) => m.id}
      empty="No members."
      actions={(m) => [copyAction("email", m.email)]}
      columns={[
        { header: "Member", cell: (m) => <Name href={userHref(m.id)} title={m.name || m.email} /> },
        { header: "Email", className: "hidden w-72 md:table-cell xl:w-[36%]", cell: (m) => m.email },
        {
          header: "Role",
          className: "w-32 xl:w-[14%]",
          cell: (m) => <span className="inline-block first-letter:uppercase">{m.role.replaceAll("_", " ")}</span>,
        },
        {
          header: "Joined",
          className: "hidden w-36 sm:table-cell xl:w-[16%]",
          cell: (m) => <Time iso={m.joined_at} relative />,
        },
      ]}
    />
  )
}
