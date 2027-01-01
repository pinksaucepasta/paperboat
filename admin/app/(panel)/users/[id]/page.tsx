"use client"

import { ConfirmEmail, ResetLink, waitingActions } from "@/components/customers/accounts"
import { useParams } from "next/navigation"
import { useState } from "react"
import { ActionDialog } from "@/components/action-dialog"
import { AuditList } from "@/components/audit-list"
import { CustomerAttention } from "@/components/customers/attention"
import { BanDialog, UnbanDialog } from "@/components/customers/ban"
import { BugReportsList } from "@/components/customers/bug-reports"
import { ErrorsList } from "@/components/customers/errors"
import { GiveDialog } from "@/components/customers/give-dialog"
import { MachinesList } from "@/components/customers/machines"
import { Allowances, Plan, Usage } from "@/components/customers/overview"
import { OwnServers } from "@/components/customers/own-servers"
import { SignIns } from "@/components/customers/sign-ins"
import { TunnelsList } from "@/components/customers/tunnels"
import { Name, Table } from "@/components/data-table"
import { ErrorBlock } from "@/components/error-block"
import { teamHref } from "@/components/links"
import { Page, Panel, RecordHeader, Tabbed } from "@/components/page"
import { ActionMenu, copyAction, type DialogControl } from "@/components/row-menu"
import { DangerRow, DangerZone } from "@/components/section"
import { Time } from "@/components/time"
import { Button } from "@/components/button"
import { operatorAction, useApiQuery, useCan, useFeature, type Data, type Schemas } from "@/lib/api"
import { planName } from "@/lib/customers"
import { useCount } from "@/lib/last-count"
import { useTab } from "@/lib/url-state"

type User = Schemas["OperatorAccountRecord"]
type Dialog = "ban" | "unban" | "give" | "sign-out" | "keys" | "reset"

const tabs = ["overview", "machines", "tunnels", "servers", "sign-ins", "errors", "bug-reports", "history"] as const
const adminTabs: (typeof tabs)[number][] = ["tunnels", "servers", "sign-ins", "history"]
const titles = {
  overview: "Overview",
  machines: "Machines",
  tunnels: "Tunnels",
  servers: "Own regions",
  "sign-ins": "Sign-ins",
  errors: "Errors",
  "bug-reports": "Bug reports",
  history: "History",
}

export default function UserPage() {
  const { id } = useParams<{ id: string }>()
  const admin = useCan("admin")
  const billing = useCan("billing")
  const sells = useFeature("billing")
  const own = useFeature("own_accounts")
  const user = useApiQuery<User>(["account", id], `/v1/admin/accounts/${encodeURIComponent(id)}`)
  const entitlements = useApiQuery<Data<"/v1/admin/billing/workspaces/{workspace_id}/entitlements">>(
    ["entitlements", id],
    sells && admin && user.data && user.data.status !== "deleted"
      ? `/v1/admin/billing/workspaces/${encodeURIComponent(`personal:${id}`)}/entitlements`
      : null,
  )
  const shown = tabs.filter((tab) => admin || !adminTabs.includes(tab))
  const [tab, setTab] = useTab(shown)
  const [dialog, setDialog] = useState<Dialog>()
  const u = user.data
  const allowed = entitlements.data ?? (entitlements.isLoading || !u ? undefined : null)
  const active = useCount("active", u && Number(u.status === "active"), 1) === 1
  const title = u && (u.display_name || u.primary_email || "Deleted user")
  const control = { open: true, onOpenChange: () => setDialog(undefined) }
  const name = title ?? ""
  const customer = u && ({ kind: "accounts", id, name, confirm: u.primary_email, revision: u.version } as const)
  return (
    <Page parent={{ href: "/users", title: "Users" }} title={title}>
      {user.isError && !u ? (
        <ErrorBlock what="this user" error={user.error} retry={() => user.refetch()} />
      ) : (
        <>
          <RecordHeader
            title={title}
            facts={
              u
                ? [
                    u.primary_email,
                    u.status === "waiting" && "Waiting for approval",
                    own && u.status === "active" && !u.email_verified && "Email not confirmed",
                    sells && planName(u.plan),
                    <>
                      Joined <Time key="j" iso={u.created_at} relative />
                    </>,
                    <>
                      Last seen <Time key="s" iso={u.last_seen_at} relative />
                    </>,
                  ]
                : []
            }
          >
            {sells && admin && billing && active && (
              <Button size="lg" disabled={!u} onClick={() => setDialog("give")}>
                Give plan or allowance
              </Button>
            )}
            <ActionMenu
              label="More"
              actions={[
                ...(u && own && admin && u.status === "active" && !u.email_verified
                  ? [
                      {
                        key: "confirm",
                        label: "Confirm email",
                        dialog: (c: DialogControl) => <ConfirmEmail {...c} id={id} email={u.primary_email} />,
                      },
                    ]
                  : []),
                ...(u ? [copyAction("email", u.primary_email)] : []),
                copyAction("user ID", id),
                ...(admin && u?.status === "waiting" ? waitingActions(id, name) : []),
              ]}
            />
          </RecordHeader>
          <CustomerAttention
            scope="personal"
            id={id}
            customer={u}
            banned={u?.status === "suspended"}
            entitlements={allowed}
            unban={() => setDialog("unban")}
            give={() => setDialog("give")}
          />
          <Tabbed
            label="User"
            value={tab}
            onChange={setTab}
            tabs={shown.map((t) => ({ id: t, title: titles[t], ...(t === "machines" && { count: u?.machines }) }))}
          >
            {tab === "overview" && (
              <>
                {sells && (
                  <>
                    {admin && u?.status !== "deleted" && <Usage query={entitlements} />}
                    <Plan record={u} />
                    <Allowances entitlements={allowed} plan={u && (u.billing ? { billing: u.billing, name } : null)} />
                  </>
                )}
                <Teams teams={u?.teams} />
                {admin && u?.status !== "deleted" && u?.status !== "waiting" && (
                  <DangerZone>
                    <DangerRow
                      title="Sign out everywhere"
                      description="Every browser, app and pb is signed out. They can sign in again."
                      action="Sign out"
                      disabled={!u}
                      onAction={() => setDialog("sign-out")}
                    />
                    {own && active && (
                      <DangerRow
                        title="New password"
                        description="Makes a link with which they choose another one."
                        action="Make a reset link"
                        disabled={!u}
                        onAction={() => setDialog("reset")}
                      />
                    )}
                    <DangerRow
                      title="Replace SSH keys"
                      description="Their machines get new keys within minutes. Open SSH sessions stay."
                      action="Replace keys"
                      disabled={!u}
                      onAction={() => setDialog("keys")}
                    />
                    {active && (
                      <DangerRow
                        title="Ban"
                        description={
                          u?.operator
                            ? "They can open this panel. Shut them out under Settings, Operators first."
                            : "They can’t sign in, and everything of theirs stops. Their data is kept."
                        }
                        disabled={!u || u.operator}
                        action="Ban"
                        onAction={() => setDialog("ban")}
                      />
                    )}
                  </DangerZone>
                )}
              </>
            )}
            {tab === "machines" && <MachinesList filters={{ account: id }} owned />}
            {tab === "tunnels" && <TunnelsList filters={{ account: id }} />}
            {tab === "servers" && <OwnServers scope="personal" id={id} />}
            {tab === "sign-ins" && <SignIns id={id} name={name} version={u?.version} />}
            {tab === "errors" && <ErrorsList account={id} />}
            {tab === "bug-reports" && <BugReportsList account={id} />}
            {tab === "history" && <AuditList filters={{ about: id }} />}
          </Tabbed>
        </>
      )}
      {u && customer && (
        <>
          {dialog === "ban" && <BanDialog {...control} customer={customer} />}
          {dialog === "unban" && <UnbanDialog {...control} customer={customer} />}
          {dialog === "give" && (
            <GiveDialog
              scope="personal"
              id={id}
              name={name}
              revision={u.billing?.revision ?? 1}
              entitlements={entitlements.data}
              close={() => setDialog(undefined)}
            />
          )}
          {dialog === "sign-out" && (
            <ActionDialog
              {...control}
              title={`Sign out ${name} everywhere?`}
              description="Every browser, app, pb, API token and recipe of theirs stops now. They can sign in again."
              target={id}
              destructive
              reason
              submitLabel="Sign out everywhere"
              pendingLabel="Signing out everywhere…"
              run={(h) =>
                operatorAction("POST", `/v1/admin/accounts/${encodeURIComponent(id)}/sessions/revoke`, h, {
                  revision: u.version,
                })
              }
            />
          )}
          {dialog === "reset" && <ResetLink {...control} id={id} name={name} />}
          {dialog === "keys" && (
            <ActionDialog
              {...control}
              title={`Replace the SSH keys of ${name}?`}
              description="Their machines accept only the new keys after their next check, within minutes. It can’t be undone, only done again."
              target={id}
              destructive
              reason
              submitLabel="Replace keys"
              pendingLabel="Replacing keys…"
              run={(h) =>
                operatorAction("POST", `/v1/admin/managed-ssh/accounts/${encodeURIComponent(id)}/rotate-user-ca`, h)
              }
            />
          )}
        </>
      )}
    </Page>
  )
}

function Teams({ teams }: { teams?: User["teams"] }) {
  const count = useCount("teams", teams?.length)
  if (count === 0) return null
  return (
    <Panel title="Teams">
      <Table
        items={teams}
        placeholders={count}
        rowKey={(t) => t.id}
        empty=""
        columns={[
          { header: "Team", cell: (t) => <Name href={teamHref(t.id)} title={t.name || t.id} /> },
          {
            header: "Role",
            className: "w-36",
            cell: (t) => <span className="inline-block first-letter:uppercase">{t.role.replaceAll("_", " ")}</span>,
          },
        ]}
      />
    </Panel>
  )
}
