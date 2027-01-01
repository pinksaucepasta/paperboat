"use client"

import { useState } from "react"
import { DeclineWaiting, InvitePerson, waitingActions } from "@/components/customers/accounts"
import { useCount } from "@/lib/last-count"
import { Button } from "@/components/button"
import { PlusIcon, ProhibitIcon } from "@phosphor-icons/react"
import { BanDialog, UnbanDialog } from "@/components/customers/ban"
import { CursorTable } from "@/components/cursor-table"
import { Name } from "@/components/data-table"
import { userHref } from "@/components/links"
import { ListToolbar } from "@/components/list-toolbar"
import { Page } from "@/components/page"
import { copyAction, type RowAction } from "@/components/row-menu"
import { Time } from "@/components/time"
import { useCan, useFeature, type Data, type Schemas } from "@/lib/api"
import { paymentFailed, planName } from "@/lib/customers"
import { formatCount } from "@/lib/format"
import { useCursorList } from "@/lib/paging"
import { useUrlParam, useUrlSearch } from "@/lib/url-state"

const banAction = (a: Schemas["OperatorAccount"]): RowAction[] => {
  const customer = {
    kind: "accounts",
    id: a.id,
    name: a.display_name || a.primary_email,
    confirm: a.primary_email,
    revision: a.version,
  } as const
  if (a.status === "deleted") return []
  if (a.status === "waiting") return waitingActions(a.id, customer.name)
  // Whoever can open this panel is shut out of it before a ban; the user's page says so.
  if (a.operator) return []
  return a.status === "suspended"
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

export default function UsersPage() {
  const admin = useCan("admin")
  const sells = useFeature("billing")
  const own = useFeature("own_accounts")
  const [inviting, setInviting] = useState(false)
  const [declining, setDeclining] = useState(false)
  const [typed, setQ, q] = useUrlSearch("q")
  const [plan, setPlan] = useUrlParam("plan")
  const [state, setState] = useUrlParam("state")
  const list = useCursorList<Data<"/v1/admin/accounts">>(
    "/v1/admin/accounts",
    { q, plan, state },
    { refetchMs: 60_000 },
  )
  const waits = useCount("waits", list.data && Number(list.data.total > 0), 1) > 0
  const filtered = Boolean(q || plan || state)
  return (
    <Page title="Users">
      <div className="flex flex-col gap-3">
        <ListToolbar
          search={{ value: typed, onChange: setQ, placeholder: "Search by name or email" }}
          filters={[
            {
              key: "state",
              label: "State",
              value: state || undefined,
              onChange: (v) => setState(v ?? ""),
              options: {
                active: "Active",
                ...(own && { waiting: "Waiting" }),
                ...(sells && { unpaid: "Payment failed" }),
                banned: "Banned",
                ...(own && { password_only: "Password only" }),
                deleted: "Deleted",
              },
            },
            ...(sells
              ? [
                  {
                    key: "plan",
                    label: "Plan",
                    value: plan || undefined,
                    onChange: (v?: string) => setPlan(v ?? ""),
                    options: { free: "Free", pro: "Paid or given" },
                  },
                ]
              : []),
          ]}
          summary={list.data && `${formatCount(list.data.total)}${list.data.total_capped ? "+" : ""} users`}
        >
          {own && admin && state === "waiting" && waits && (
            <Button size="lg" variant="outline" disabled={!list.data} onClick={() => setDeclining(true)}>
              Decline all
            </Button>
          )}
          {own && admin && (
            <Button size="lg" onClick={() => setInviting(true)}>
              <PlusIcon data-icon="inline-start" />
              Invite person
            </Button>
          )}
        </ListToolbar>
        {inviting && <InvitePerson open onOpenChange={setInviting} />}
        {declining && <DeclineWaiting open onOpenChange={setDeclining} />}
        <CursorTable
          what="the users"
          list={list}
          rows={(d) => d.items}
          rowKey={(a) => a.id}
          empty={filtered ? "No users match." : "No users yet."}
          columns={[
            {
              header: "User",
              cell: (a) => (
                <Name
                  href={userHref(a.id)}
                  title={a.display_name || a.primary_email || "Deleted user"}
                  state={
                    a.status === "suspended"
                      ? { label: "Banned", bad: true }
                      : a.status === "waiting"
                        ? { label: "Waiting" }
                        : undefined
                  }
                />
              ),
            },
            { header: "Email", className: "hidden w-56 md:table-cell xl:w-[24%]", cell: (a) => a.primary_email },
            ...(sells
              ? [
                  {
                    header: "Plan",
                    className: "hidden w-32 sm:table-cell xl:w-[13%]",
                    cell: (a: Schemas["OperatorAccount"]) =>
                      paymentFailed(a.billing_state) ? (
                        <span className="text-destructive">Payment failed</span>
                      ) : (
                        planName(a.plan)
                      ),
                  },
                ]
              : []),
            { header: "Machines", className: "hidden w-24 md:table-cell xl:w-[9%]", cell: (a) => a.machines },
            {
              header: "Last seen",
              className: "w-32 xl:w-[13%]",
              cell: (a) => <Time iso={a.last_seen_at} relative />,
            },
            {
              header: "Joined",
              className: "hidden w-32 lg:table-cell xl:w-[13%]",
              cell: (a) => <Time iso={a.created_at} relative />,
            },
          ]}
          actions={(a) => [
            copyAction("email", a.primary_email),
            copyAction("user ID", a.id),
            ...(admin ? banAction(a) : []),
          ]}
        />
      </div>
    </Page>
  )
}
