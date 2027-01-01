"use client"

import { useState } from "react"
import { NewTeam } from "@/components/customers/accounts"
import { Button } from "@/components/button"
import { PlusIcon, ProhibitIcon } from "@phosphor-icons/react"
import { BanDialog, UnbanDialog } from "@/components/customers/ban"
import { CursorTable } from "@/components/cursor-table"
import { Name } from "@/components/data-table"
import { Owner, teamHref, teamName } from "@/components/links"
import { ListToolbar } from "@/components/list-toolbar"
import { Page } from "@/components/page"
import { copyAction, type RowAction } from "@/components/row-menu"
import { Time } from "@/components/time"
import { useCan, useFeature, type Data, type Schemas } from "@/lib/api"
import { paymentFailed, planName } from "@/lib/customers"
import { formatCount } from "@/lib/format"
import { useCursorList } from "@/lib/paging"
import { useUrlParam, useUrlSearch } from "@/lib/url-state"

type Team = Schemas["OperatorTeam"]

const banAction = (t: Team): RowAction[] => {
  const customer = { kind: "teams", id: t.id, name: teamName(t), revision: t.generation } as const
  if (t.deleted_at) return []
  return t.banned_at
    ? [{ key: "unban", label: "Lift ban", dialog: (c) => <UnbanDialog {...c} customer={customer} /> }]
    : [
        {
          key: "ban",
          label: "Ban",
          icon: ProhibitIcon,
          destructive: true,
          dialog: (c) => <BanDialog {...c} customer={customer} />,
        },
      ]
}

export default function TeamsPage() {
  const admin = useCan("admin")
  const sells = useFeature("billing")
  const own = useFeature("own_accounts")
  const [creating, setCreating] = useState(false)
  const [typed, setQ, q] = useUrlSearch("q")
  const [state, setState] = useUrlParam("state")
  const list = useCursorList<Data<"/v1/admin/teams">>("/v1/admin/teams", { q, state }, { refetchMs: 60_000 })
  return (
    <Page title="Teams">
      <div className="flex flex-col gap-3">
        <ListToolbar
          search={{ value: typed, onChange: setQ, placeholder: "Search by team or owner" }}
          filters={[
            {
              key: "state",
              label: "State",
              value: state || undefined,
              onChange: (v) => setState(v ?? ""),
              options: {
                active: "Active",
                ...(sells && { unpaid: "Payment failed" }),
                banned: "Banned",
                deleted: "Deleted",
              },
            },
          ]}
          summary={list.data && `${formatCount(list.data.total)}${list.data.total_capped ? "+" : ""} teams`}
        >
          {own && admin && (
            <Button size="lg" onClick={() => setCreating(true)}>
              <PlusIcon data-icon="inline-start" />
              Create team
            </Button>
          )}
        </ListToolbar>
        {creating && <NewTeam open onOpenChange={setCreating} />}
        <CursorTable
          what="the teams"
          list={list}
          rows={(d) => d.items}
          rowKey={(t) => t.id}
          empty={q || state ? "No teams match." : "No teams yet."}
          columns={[
            {
              header: "Team",
              cell: (t) => (
                <Name
                  href={teamHref(t.id)}
                  title={teamName(t)}
                  state={t.suspended ? { label: t.banned_at ? "Banned" : "Paused", bad: true } : undefined}
                />
              ),
            },
            {
              header: "Owner",
              className: "hidden w-48 md:table-cell xl:w-[22%]",
              cell: (t) => <Owner person={t.owner} />,
            },
            ...(sells
              ? [
                  {
                    header: "Plan",
                    className: "hidden w-36 sm:table-cell xl:w-[15%]",
                    cell: (t: Team) =>
                      paymentFailed(t.billing_state) ? (
                        <span className="text-destructive">Payment failed</span>
                      ) : (
                        planName(t.plan)
                      ),
                  },
                ]
              : []),
            { header: "Members", className: "w-24 xl:w-[10%]", cell: (t) => t.members },
            { header: "Machines", className: "hidden w-24 md:table-cell xl:w-[10%]", cell: (t) => t.machines },
            {
              header: "Created",
              className: "hidden w-32 lg:table-cell xl:w-[14%]",
              cell: (t) => <Time iso={t.created_at} relative />,
            },
          ]}
          actions={(t) => [copyAction("team ID", t.id), ...(admin ? banAction(t) : [])]}
        />
      </div>
    </Page>
  )
}
