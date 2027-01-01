"use client"

import { useState } from "react"
import { DeclineWaiting, invitationActions, InvitePerson, waitingActions } from "@/components/customers/accounts"
import { useCount } from "@/lib/last-count"
import { Button } from "@/components/button"
import { PlusIcon, ProhibitIcon } from "@phosphor-icons/react"
import { BanDialog, UnbanDialog } from "@/components/customers/ban"
import { CursorTable } from "@/components/cursor-table"
import { Name } from "@/components/data-table"
import { ErrorBlock } from "@/components/error-block"
import { userHref } from "@/components/links"
import { ListToolbar } from "@/components/list-toolbar"
import { Page } from "@/components/page"
import { copyAction, type RowAction } from "@/components/row-menu"
import { Time } from "@/components/time"
import { useCan, useFeature, type Data, type Schemas } from "@/lib/api"
import { paymentFailed, planName } from "@/lib/customers"
import { formatCount } from "@/lib/format"
import { useAllPages, useCursorList } from "@/lib/paging"
import { useUrlParam, useUrlSearch } from "@/lib/url-state"

type Invitation = Schemas["OperatorInvitation"]
type Row = Schemas["OperatorAccount"] | Invitation
const isInvitation = (row: Row): row is Invitation => "expires_at" in row
const invitationsPath = "/v1/admin/users/invitations"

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
  const onlyInvited = own && admin && state === "invited"
  const list = useCursorList<Data<"/v1/admin/accounts"> | Data<"/v1/admin/users/invitations">>(
    onlyInvited ? invitationsPath : "/v1/admin/accounts",
    onlyInvited ? { q } : { q, plan, state },
    { refetchMs: 60_000 },
  )
  // Who is invited stands before the users, on the first page.
  const invited = useAllPages<Invitation>(
    own && admin && !state && !plan && list.page === 1
      ? `${invitationsPath}${q && `?${new URLSearchParams({ q })}`}`
      : null,
    60_000,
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
                ...(own && admin && { invited: "Invited" }),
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
          summary={
            list.data &&
            `${formatCount(list.data.total)}${list.data.total_capped ? "+" : ""} ${onlyInvited ? "invited" : "users"}`
          }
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
        {invited.isError && !invited.data && (
          <ErrorBlock what="the invitations" error={invited.error} retry={() => invited.refetch()} />
        )}
        <CursorTable
          what="the users"
          list={invited.isLoading ? ({ ...list, data: undefined } as typeof list) : list}
          rows={(d): Row[] => [...(invited.data ?? []), ...d.items]}
          // A new link gives an invitation a new ID; its row stays, with the dialog that shows the link.
          rowKey={(a) => (isInvitation(a) ? `${a.team_id ?? ""}:${a.email}` : a.id)}
          empty={filtered ? "No users match." : "No users yet."}
          columns={[
            {
              header: "User",
              cell: (a) =>
                isInvitation(a) ? (
                  <Name
                    title={a.email}
                    mark={<span className="text-xs text-muted-foreground trim-cap md:hidden">Invited</span>}
                  />
                ) : (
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
            {
              header: "Email",
              className: "hidden w-56 md:table-cell xl:w-[24%]",
              cell: (a) =>
                isInvitation(a) ? (a.team_name ? `Invited to ${a.team_name}` : "Invited") : a.primary_email,
            },
            ...(sells
              ? [
                  {
                    header: "Plan",
                    className: "hidden w-32 sm:table-cell xl:w-[13%]",
                    cell: (a: Row) =>
                      isInvitation(a) ? null : paymentFailed(a.billing_state) ? (
                        <span className="text-destructive">Payment failed</span>
                      ) : (
                        planName(a.plan)
                      ),
                  },
                ]
              : []),
            {
              header: "Machines",
              className: "hidden w-24 md:table-cell xl:w-[9%]",
              cell: (a) => (isInvitation(a) ? null : a.machines),
            },
            {
              header: "Last seen",
              className: "w-32 xl:w-[13%]",
              cell: (a) =>
                isInvitation(a) ? (
                  <>
                    Ends <Time iso={a.expires_at} relative />
                  </>
                ) : (
                  <Time iso={a.last_seen_at} relative />
                ),
            },
            {
              header: "Joined",
              className: "hidden w-40 lg:table-cell xl:w-[16%]",
              cell: (a) =>
                isInvitation(a) ? (
                  <>
                    Sent <Time iso={a.sent_at} relative />
                  </>
                ) : (
                  <Time iso={a.created_at} relative />
                ),
            },
          ]}
          actions={(a) =>
            isInvitation(a)
              ? invitationActions(a)
              : [copyAction("email", a.primary_email), copyAction("user ID", a.id), ...(admin ? banAction(a) : [])]
          }
        />
      </div>
    </Page>
  )
}
