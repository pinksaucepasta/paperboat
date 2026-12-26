"use client"

import { LinkIcon, PlusIcon } from "@phosphor-icons/react"
import { useState } from "react"
import { ActionDialog } from "@/components/action-dialog"
import { CursorTable } from "@/components/cursor-table"
import { Name } from "@/components/data-table"
import { ErrorBlock } from "@/components/error-block"
import { ChoiceField, TextField } from "@/components/fields"
import { operatorName } from "@/components/links"
import { ListToolbar } from "@/components/list-toolbar"
import { copyAction, type DialogControl, type RowAction } from "@/components/row-menu"
import { Time } from "@/components/time"
import { Button } from "@/components/button"
import { Skeleton } from "@/components/ui/skeleton"
import { operatorAction, useOperator, useFeature, type Data, type Schemas } from "@/lib/api"
import { useAllPages, useCursorList } from "@/lib/paging"
import { useTimeFormat } from "@/lib/use-time-format"

type Operator = Schemas["OperatorSummary"]
type Role = Operator["role"]

const roles: Record<Role, { label: string; detail: string }> = {
  support: { label: "Support", detail: "Users, teams and errors" },
  billing: { label: "Billing", detail: "Users, teams and payments" },
  operations: { label: "Operations", detail: "Problems, abuse, regions and releases" },
  admin: { label: "Admin", detail: "Everything" },
}
const pathOf = (o: Operator, action: string) => `/v1/admin/operators/${encodeURIComponent(o.id)}/${action}`

/** The link an invited operator opens; what follows the # never reaches a server or its logs. */
const linkOf = (email: string, token: string) =>
  `${window.location.origin}/login#${new URLSearchParams({ invite: token, email })}`

/** Invite an operator, or give one who has not signed in yet (`again`) a new link. */
function InviteDialog({ again, ...control }: { again?: Operator } & DialogControl) {
  const [email, setEmail] = useState(again?.email ?? "")
  const own = useFeature("own_accounts")
  // Whoever runs their own server has admins and nobody else in here.
  const [role, setRole] = useState<string>(again?.role ?? (own ? "admin" : "support"))
  const to = email.trim()
  return (
    <ActionDialog<{ setup_token?: string }>
      {...control}
      title={own ? "Add an admin" : again ? `New link for ${again.email}` : "Invite an operator"}
      description={
        own
          ? "Somebody with an account on this server. They sign in to this panel with it and can do everything here."
          : `You get a link for them. It works once, for 3 days.${again ? " The old one stops working." : ""}`
      }
      target="operators"
      submitLabel={own ? "Add" : "Make the link"}
      pendingLabel={own ? "Adding…" : "Making the link…"}
      valid={/^[^@\s]+@[^@\s]+$/.test(to)}
      run={(h) => operatorAction("POST", "/v1/admin/operators", h, { email: to, role })}
      secrets={(r) => (r.setup_token ? [{ label: `Link for ${to}`, value: linkOf(to, r.setup_token) }] : [])}
    >
      {!again && (
        <>
          <TextField label="Email" type="email" value={email} onChange={setEmail} autoComplete="off" />
          {!own && (
            <ChoiceField
              label="Role"
              value={role}
              onChange={setRole}
              options={Object.entries(roles).map(([value, r]) => ({ value, ...r }))}
            />
          )}
        </>
      )}
    </ActionDialog>
  )
}

function EndSessionsDialog({ operator: o, ...control }: { operator: Operator } & DialogControl) {
  const [session, setSession] = useState("all")
  const sessions = useAllPages<Schemas["OperatorSession"]>(pathOf(o, "sessions"), "sessions")
  const time = useTimeFormat()
  return (
    <ActionDialog
      {...control}
      title={`Sign out ${operatorName(o)}?`}
      description="They can sign in again."
      target={o.id}
      destructive
      reason
      submitLabel="Sign out"
      pendingLabel="Signing out…"
      run={(h) => operatorAction("POST", pathOf(o, "sessions/revoke"), h, { session_id: session })}
    >
      {sessions.isError ? (
        <ErrorBlock what="where they are signed in" error={sessions.error} retry={() => sessions.refetch()} />
      ) : !sessions.data ? (
        <Skeleton className="h-9 w-full" />
      ) : (
        <ChoiceField
          label="Where"
          value={session}
          onChange={setSession}
          options={[
            { value: "all", label: "Everywhere" },
            ...sessions.data.map((s) => ({ value: s.id, label: `Signed in ${time.dateTime(s.created_at)}` })),
          ]}
        />
      )}
    </ActionDialog>
  )
}

function actionsFor(o: Operator, mine: boolean): RowAction[] {
  const copy = copyAction("email", o.email)
  if (mine) return [copy]
  if (o.status === "disabled")
    return [
      copy,
      {
        key: "enable",
        label: "Let in again",
        dialog: (c) => (
          <ActionDialog
            {...c}
            title={`Let ${operatorName(o)} in again?`}
            description="They can sign in again."
            target={o.id}
            submitLabel="Let in"
            pendingLabel="Letting in…"
            run={(h) => operatorAction("POST", pathOf(o, "enable"), h, {})}
          />
        ),
      },
    ]
  return [
    copy,
    ...(o.invited
      ? [
          {
            key: "link",
            label: "New link",
            icon: LinkIcon,
            dialog: (c) => <InviteDialog {...c} again={o} />,
          } satisfies RowAction,
        ]
      : []),
    ...(o.live_sessions > 0
      ? [
          {
            key: "sessions",
            label: "Sign out",
            destructive: true,
            dialog: (c) => <EndSessionsDialog {...c} operator={o} />,
          } satisfies RowAction,
        ]
      : []),
    ...(o.mfa_enrolled
      ? [
          {
            key: "authenticator",
            label: "Reset authenticator",
            destructive: true,
            dialog: (c) => (
              <ActionDialog
                {...c}
                title={`Reset the authenticator of ${operatorName(o)}?`}
                description="They are signed out and set up a new one with their password. Make sure it is really them who asks."
                target={o.id}
                destructive
                reason
                confirmName={o.email}
                submitLabel="Reset"
                pendingLabel="Resetting…"
                run={(h) => operatorAction("POST", pathOf(o, "mfa-reset"), h, {})}
              />
            ),
          } satisfies RowAction,
        ]
      : []),
    {
      key: "disable",
      label: "Shut out",
      destructive: true,
      dialog: (c) => (
        <ActionDialog
          {...c}
          title={`Shut out ${operatorName(o)}?`}
          description="They are signed out now and can’t sign in. You can let them in again."
          target={o.id}
          destructive
          reason
          confirmName={o.email}
          submitLabel="Shut out"
          pendingLabel="Shutting out…"
          run={(h) => operatorAction("POST", pathOf(o, "disable"), h, {})}
        />
      ),
    },
  ]
}

/** Who works in this panel. */
export function Operators() {
  const me = useOperator()
  const own = useFeature("own_accounts")
  const [inviting, setInviting] = useState(false)
  const list = useCursorList<Data<"/v1/admin/operators">>("/v1/admin/operators", {}, { refetchMs: 60_000 })
  return (
    <div className="flex flex-col gap-3">
      <ListToolbar>
        <Button size="lg" onClick={() => setInviting(true)}>
          <PlusIcon data-icon="inline-start" />
          {own ? "Add admin" : "Invite operator"}
        </Button>
      </ListToolbar>
      <CursorTable
        what="the operators"
        list={list}
        rows={(d) => d.operators}
        rowKey={(o) => o.id}
        empty="No operators yet."
        actions={(o) => actionsFor(o, o.email === me?.email)}
        columns={[
          {
            header: "Operator",
            cell: (o) => (
              <Name
                title={operatorName(o)}
                mark={
                  <span className="shrink-0 text-xs text-muted-foreground trim-cap">
                    {o.email === me?.email
                      ? "You"
                      : o.status === "disabled"
                        ? ""
                        : o.invited
                          ? "Invited"
                          : !o.mfa_enrolled
                            ? "No authenticator"
                            : ""}
                  </span>
                }
                state={o.status === "disabled" ? { label: "Shut out" } : undefined}
              />
            ),
          },
          { header: "Email", className: "hidden w-56 lg:table-cell xl:w-[23%]", cell: (o) => o.email },
          ...(own
            ? []
            : [{ header: "Role", className: "w-28 xl:w-[11%]", cell: (o: Operator) => roles[o.role].label }]),
          {
            header: "Signed in",
            className: "hidden w-28 md:table-cell xl:w-[12%]",
            cell: (o) =>
              o.live_sessions === 0 ? "Nowhere" : o.live_sessions === 1 ? "In 1 place" : `In ${o.live_sessions} places`,
          },
          {
            header: "Last seen",
            className: "hidden w-32 sm:table-cell xl:w-[13%]",
            cell: (o) => (o.last_sign_in_at ? <Time iso={o.last_sign_in_at} relative /> : "Never"),
          },
          {
            header: "Added",
            className: "hidden w-32 lg:table-cell xl:w-[13%]",
            cell: (o) => <Time iso={o.created_at} relative />,
          },
        ]}
      />
      {inviting && <InviteDialog open onOpenChange={setInviting} />}
    </div>
  )
}
